// Copyright 2026, Dario Casalinuovo. All rights reserved.

package agent_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"juno.local/junocode/internal/agent"
	"juno.local/junocode/internal/agent/agenttest"
	"juno.local/junocode/internal/provider"
)

// summaryLit is the agent's compaction prompt.
const summaryLit = "Summarize the conversation so far for your own later use: the user's goal, what was " +
	"done, files and commands that matter, decisions, and what remains. Be concise and factual."

// recProv answers tool calls for n steps, then text; it records each request
// and reports usage as a function of the request. ns gives a fresh tool-call
// budget per Send; argvs the command per call of each Send.
type recProv struct {
	mu    sync.Mutex
	n     int
	ns    []int
	argvs [][]string
	cur   []string
	turn  int
	call  int
	argv  string
	reqs  []provider.Request
	usage func(provider.Request) *provider.Usage
}

func (p *recProv) next(req provider.Request) provider.Response {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(req.Messages) > 0 && len(p.ns) > 0 {
		last := req.Messages[len(req.Messages)-1]
		if last.Role == "user" && last.Content != summaryLit { // fresh Send
			if p.turn < len(p.ns) {
				p.n = p.ns[p.turn]
			}
			if p.turn < len(p.argvs) {
				p.cur = p.argvs[p.turn]
			}
			p.call = 0
			p.turn++
		}
	}
	cp := provider.Request{Model: req.Model, Tools: req.Tools, Messages: append([]provider.Message(nil), req.Messages...)}
	p.reqs = append(p.reqs, cp)
	if len(req.Messages) > 0 && req.Messages[len(req.Messages)-1].Content == summaryLit {
		return provider.Response{Text: "SUMMARY-TEXT"}
	}
	r := provider.Response{Text: "done"}
	if p.n > 0 {
		p.n--
		argv := p.argv
		if p.call < len(p.cur) {
			argv = p.cur[p.call]
		}
		p.call++
		b, _ := json.Marshal(map[string]any{"command": argv})
		r = provider.Response{ToolCalls: []provider.ToolCall{{ID: fmt.Sprintf("c%d", len(p.reqs)), Name: "bash", Arguments: b}}}
	}
	if p.usage != nil {
		r.Usage = p.usage(req)
	} else {
		r.Usage = p.usageFor(req)
	}
	return r
}

// usageFor is the default usage: a faithful report at 3 bytes per token, as
// a provider that tokenises the same way would.
func (p *recProv) usageFor(r provider.Request) *provider.Usage {
	return &provider.Usage{Prompt: tokens(r), Completion: 5, Cached: tokens(r) * 3 / 4}
}

func (p *recProv) Complete(ctx context.Context, req provider.Request) (provider.Response, error) {
	return p.next(req), nil
}

func (p *recProv) Stream(ctx context.Context, req provider.Request) (<-chan provider.Chunk, error) {
	r := p.next(req)
	ch := make(chan provider.Chunk, 4)
	if r.Text != "" {
		ch <- provider.Chunk{Delta: r.Text}
	}
	for i := range r.ToolCalls {
		ch <- provider.Chunk{ToolCall: &r.ToolCalls[i]}
	}
	if r.Usage != nil {
		ch <- provider.Chunk{Usage: r.Usage}
	}
	close(ch)
	return ch, nil
}

func ctxAgent(t *testing.T, p provider.Provider) (*agent.Agent, *txLog) {
	tx := &txLog{}
	l := agenttest.Local{Dir: t.TempDir()}
	cfg := agent.Config{Workspace: l.Dir, CheckpointDir: t.TempDir(), Prov: p, SB: l, Spawner: l, Tx: tx,
		Approve: map[string]string{"run": "allow"}, CoreTools: true, ContextWindow: ctxWindow, ContextReserve: 1000, MaxSteps: 20}
	// pad the system prompt so the fixed overhead (system message + tool
	// defs) is exactly fixedOverhead bytes, whatever the tool set
	defs := 0
	for _, td := range agent.New(cfg).Tools() {
		defs += len(td.Name) + len(td.Description) + len(td.Parameters)
	}
	pad := fixedOverhead - defs - len("system") - 16 - len("test agent")
	if pad < 0 {
		t.Fatalf("tool defs are %d bytes, over the harness overhead %d: raise fixedOverhead and the sizes below", defs, fixedOverhead)
	}
	cfg.System = "test agent" + strings.Repeat(".", pad)
	return agent.New(cfg), tx
}

// fixedOverhead is the system prompt plus tool defs, in bytes.
const (
	fixedOverhead = 6700
	ctxWindow     = 10300 // the window grew with the tool defs
)

// tokens is a full recount of a request at 3 bytes per token, mirroring the
// agent's estimate().
func tokens(r provider.Request) int {
	b := 0
	for _, t := range r.Tools {
		b += len(t.Name) + len(t.Description) + len(t.Parameters)
	}
	for _, m := range r.Messages {
		b += len(m.Content) + len(m.Role) + 16
		for _, c := range m.ToolCalls {
			b += len(c.Name) + len(c.Arguments) + 16
		}
	}
	return b / 3
}

// elidedMsgs counts elided tool results in a request.
func elidedMsgs(r provider.Request) int {
	n := 0
	for _, m := range r.Messages {
		if m.Role == "tool" && strings.HasPrefix(m.Content, "[output elided: ") {
			n++
		}
	}
	return n
}

// lastUserIdx is the position of the last user message, -1 if none.
func lastUserIdx(r provider.Request) int {
	for i := len(r.Messages) - 1; i >= 0; i-- {
		if r.Messages[i].Role == "user" {
			return i
		}
	}
	return -1
}

// noCurrentTurnStubs fails if any request elides a result that comes after
// its last user message.
func noCurrentTurnStubs(t *testing.T, reqs []provider.Request) {
	t.Helper()
	for i, r := range reqs {
		lu := lastUserIdx(r)
		for j, m := range r.Messages {
			if m.Role == "tool" && j > lu && strings.HasPrefix(m.Content, "[output elided: ") {
				t.Fatalf("request %d elides a current-turn result", i)
			}
		}
	}
}

func TestPrefixStable(t *testing.T) {
	p := &recProv{n: 4, argv: "echo hi", usage: func(provider.Request) *provider.Usage { return &provider.Usage{Prompt: 500, Completion: 5} }}
	a, _ := ctxAgent(t, p)
	a.Send("go")
	a.Wait()
	if len(p.reqs) < 5 {
		t.Fatalf("%d requests", len(p.reqs))
	}
	for i := 1; i < len(p.reqs); i++ {
		old, _ := json.Marshal(p.reqs[i-1].Messages)
		cur, _ := json.Marshal(p.reqs[i].Messages)
		if !strings.HasPrefix(string(cur), strings.TrimSuffix(string(old), "]")) {
			t.Fatalf("request %d does not extend request %d", i, i-1)
		}
		ot, _ := json.Marshal(p.reqs[i-1].Tools)
		ct, _ := json.Marshal(p.reqs[i].Tools)
		if string(ot) != string(ct) {
			t.Fatal("tool list changed")
		}
	}
	if p.reqs[0].Messages[0].Role != "system" {
		t.Fatal("system prompt not first")
	}
}

// makeArgvs repeats one command n times.
func makeArgvs(argv string, n int) []string {
	// same length, distinct output: identical call+result runs trip the
	// loop guard
	out := make([]string, n)
	for i := range out {
		out[i] = strings.TrimSuffix(argv, "x") + string(rune('a'+i%26))
	}
	return out
}

// Sizes for the elision scenarios, derived from the measured fixed overhead
// (system prompt + tool defs, 5826 bytes in this harness): a huge result is
// worth ~6377 tokens, a small one ~441 at 3 bytes/token.
const (
	hugeArgv  = "head -c 19000 /dev/zero | tr '\\0' x"
	smallArgv = "head -c 1200 /dev/zero | tr '\\0' x"
)

// TestElideLowWater: elision is only observable from the turn after the
// results (until then everything sits after the last user message), so this
// drives a second Send. Turn 1 makes one huge and one small result and stays
// under the limit; turn 2 pushes it over. The huge oldest result alone brings
// the estimate under the 5400-token low-water mark, so the small results —
// including the current-turn one — must stay intact.
func TestElideLowWater(t *testing.T) {
	p := &recProv{ns: []int{2, 2}, argvs: [][]string{{hugeArgv, smallArgv}, {smallArgv, smallArgv}}}
	a, tx := ctxAgent(t, p)
	a.Send("go")
	a.Wait()
	a.Send("more")
	a.Wait()
	if len(tx.find("compact")) != 0 {
		t.Fatal("compacted although elision was enough")
	}
	if len(tx.find("elide")) != 1 {
		t.Fatalf("%d elide records, want 1", len(tx.find("elide")))
	}
	last := p.reqs[len(p.reqs)-1]
	if n := tokens(last); n > 5400 {
		t.Fatalf("estimate after elide = %d, want <= low water 5400", n)
	}
	var tools []provider.Message
	for _, m := range last.Messages {
		if m.Role == "tool" {
			tools = append(tools, m)
		}
	}
	if len(tools) != 4 {
		t.Fatalf("%d tool results, want 4", len(tools))
	}
	if !strings.HasPrefix(tools[0].Content, "[output elided: ") {
		t.Fatal("oldest (huge) result not elided")
	}
	for i, m := range tools[1:] {
		if strings.HasPrefix(m.Content, "[output elided: ") {
			t.Fatalf("result %d elided although low water was reached", i+1)
		}
	}
	u := tx.find("usage")
	if len(u) == 0 || u[len(u)-1]["total_cached"].(int) == 0 {
		t.Fatalf("usage records: %v", u)
	}
}

// TestElideCurrentTurn: with three huge results in the current turn the agent
// stays over the limit after eliding the old one, so it compacts; the
// current-turn results are never elided.
func TestElideCurrentTurn(t *testing.T) {
	p := &recProv{ns: []int{1, 3}, argvs: [][]string{{hugeArgv}, {hugeArgv, hugeArgv, hugeArgv}}}
	a, tx := ctxAgent(t, p)
	a.Send("go")
	a.Wait()
	a.Send("more")
	a.Wait()
	if len(tx.find("compact")) == 0 {
		t.Fatal("no compaction although still over limit")
	}
	if len(tx.find("elide")) != 1 {
		t.Fatalf("%d elide records, want 1", len(tx.find("elide")))
	}
	noCurrentTurnStubs(t, p.reqs)
}

// TestEstimateAfterElide: the estimate recorded at elision time must equal a
// full recount at 3 bytes/token of the next request sent (never undercount).
func TestEstimateAfterElide(t *testing.T) {
	p := &recProv{ns: []int{2, 2}, argvs: [][]string{{hugeArgv, smallArgv}, {smallArgv, smallArgv}}}
	a, tx := ctxAgent(t, p)
	a.Send("go")
	a.Wait()
	a.Send("more")
	a.Wait()
	rec := tx.find("elide")
	if len(rec) == 0 {
		t.Fatal("no elision")
	}
	before, _ := rec[0]["before"].(int)
	est, _ := rec[0]["after"].(int)
	var next *provider.Request // first request sent after the elision
	for i := range p.reqs {
		if elidedMsgs(p.reqs[i]) > 0 {
			next = &p.reqs[i]
			break
		}
	}
	if next == nil {
		t.Fatal("nothing elided")
	}
	if want := tokens(*next); est != want {
		t.Fatalf("estimate %d != full recount %d", est, want)
	}
	if before <= est {
		t.Fatalf("before %d not above after %d", before, est)
	}
	if est > 5400 {
		t.Fatalf("estimate %d above low water", est)
	}
}

// TestCompactWhenElideFails: one old small result and a long run of
// current-turn ones: eliding the old stub frees too little, the estimate
// stays over the low-water mark, and the agent compacts. Current-turn
// results stay intact.
func TestCompactWhenElideFails(t *testing.T) {
	cur := makeArgvs(smallArgv, 16)
	p := &recProv{ns: []int{1, 16}, argvs: [][]string{{smallArgv}, cur}}
	a, tx := ctxAgent(t, p)
	a.Send("go")
	a.Wait()
	a.Send("more")
	a.Wait()
	rec := tx.find("elide")
	if len(rec) == 0 {
		t.Fatal("no elision")
	}
	est, _ := rec[0]["after"].(int)
	if est <= 5400 {
		t.Fatalf("elide reached low water (%d), compact should not be needed", est)
	}
	c := tx.find("compact")
	if len(c) == 0 {
		t.Fatal("no compaction although elision left the history over the limit")
	}
	var post *provider.Request
	for i := range p.reqs {
		if m := p.reqs[i].Messages; len(m) >= 3 && strings.Contains(m[1].Content, "SUMMARY-TEXT") {
			post = &p.reqs[i]
			break
		}
	}
	if post == nil {
		t.Fatal("no request after compaction")
	}
	if n := tokens(*post); n > ctxWindow-1000 {
		t.Fatalf("post-compact request %d tokens, over the limit", n)
	}
	noCurrentTurnStubs(t, p.reqs)
}

func TestCompact(t *testing.T) {
	p := &recProv{n: 5, argv: "head -c 20000 /dev/zero | tr '\\0' x",
		usage: func(r provider.Request) *provider.Usage { return &provider.Usage{Prompt: 9500, Completion: 5} }}
	a, tx := ctxAgent(t, p)
	a.Send("go")
	a.Wait()
	c := tx.find("compact")
	if len(c) == 0 {
		t.Fatal("no compaction")
	}
	var post *provider.Request
	for i := range p.reqs {
		m := p.reqs[i].Messages
		if len(m) == 3 && strings.Contains(m[1].Content, "SUMMARY-TEXT") {
			post = &p.reqs[i]
			break
		}
	}
	if post == nil {
		t.Fatal("no request after compaction")
	}
	if post.Messages[0].Role != "system" || post.Messages[2].Role != "user" || post.Messages[2].Content != "go" {
		t.Fatalf("bad history: %+v", post.Messages)
	}
}

// TestLongSession: eight turns of two tool calls each cross the limit again
// and again. Every crossing elides at most once, down to the low-water mark,
// the estimate never undercounts the next request (the provider reports at
// 3 bytes per token), requests stay under the limit and current-turn results
// are never elided.
func TestLongSession(t *testing.T) {
	big := fmt.Sprintf("head -c 4000 /dev/zero | tr '\\0' x")
	turn := []string{big, smallArgv}
	ns := make([]int, 8)
	argvs := make([][]string, 8)
	for i := range ns {
		ns[i] = 2
		argvs[i] = turn
	}
	p := &recProv{ns: ns, argvs: argvs}
	a, tx := ctxAgent(t, p)
	a.Send("go")
	a.Wait()
	for i := 1; i < 8; i++ {
		a.Send(fmt.Sprintf("step %d", i))
		a.Wait()
	}
	elides := tx.find("elide")
	if len(elides) < 2 {
		t.Fatalf("%d elides over 8 turns, crossings were missed", len(elides))
	}
	for _, e := range elides {
		before, _ := e["before"].(int)
		after, _ := e["after"].(int)
		if before <= 9000 {
			t.Fatalf("elide at estimate %d, not over the limit", before)
		}
		if after > 5400 {
			t.Fatalf("elide stopped at %d, above low water", after)
		}
	}
	// each elide must be followed by renewed growth before the next one,
	// and its estimate must not undercount the next request sent
	last := -1
	for _, r := range p.reqs {
		if elidedMsgs(r) > 0 {
			last = tokens(r)
			continue
		}
		if last >= 0 {
			if last < 5400-441 {
				t.Fatalf("request %d tokens after %d: elided again without a crossing", tokens(r), last)
			}
			last = -1
		}
	}
	// every request stays under the limit and never elides the current turn
	for i, r := range p.reqs {
		if n := tokens(r); n > ctxWindow-1000 {
			t.Fatalf("request %d at %d tokens, over the limit", i, n)
		}
	}
	noCurrentTurnStubs(t, p.reqs)
	// the newest result of the last request is intact
	var newest provider.Message
	for _, m := range p.reqs[len(p.reqs)-1].Messages {
		if m.Role == "tool" {
			newest = m
		}
	}
	if strings.HasPrefix(newest.Content, "[output elided: ") {
		t.Fatal("newest result elided")
	}
}

func TestCompactCommand(t *testing.T) {
	p := &recProv{n: 1, argv: "echo hi"}
	a, tx := ctxAgent(t, p)
	a.Send("go")
	a.Wait()
	if err := a.Compact(); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	if len(tx.find("compact")) != 1 {
		t.Fatal("forced compaction not recorded")
	}
}

// TestCompactManySmallCalls: the jsh shape. One turn of many calls whose
// arguments, not their outputs, fill the window. There is nothing old to
// elide, so the agent must compact instead of eliding on every step.
func TestCompactManySmallCalls(t *testing.T) {
	cur := make([]string, 18)
	for i := range cur {
		cur[i] = "true " + strings.Repeat(string(rune('a'+i)), 1500)
	}
	p := &recProv{ns: []int{1, 18}, argvs: [][]string{{"true"}, cur}}
	a, tx := ctxAgent(t, p)
	a.Send("go")
	a.Wait()
	a.Send("more")
	a.Wait()
	if n := len(tx.find("elide")); n > 1 {
		t.Fatalf("%d elide passes, want at most 1", n)
	}
	if len(tx.find("compact")) == 0 {
		t.Fatal("no compaction although the calls filled the window")
	}
	for i, r := range p.reqs {
		if est := tokens(r); est > ctxWindow-1000+600 {
			t.Fatalf("request %d is %d tokens, over the %d limit", i, est, ctxWindow-1000)
		}
	}
}
