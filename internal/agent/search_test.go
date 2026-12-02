// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package agent_test

import (
	"context"
	"encoding/base64"
	"fmt"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/JunoVM/junocode/internal/agent"
	"github.com/JunoVM/junocode/internal/provider"
	"github.com/JunoVM/junocode/internal/web"
)

// fakeSearchFetcher answers every __req cell run with a fixed exa reply and
// records the request bodies (and the number of runs).
func fakeSearchFetcher(runs *int, bodies *[]string) *web.Fetcher {
	return &web.Fetcher{Exe: "x",
		Resolve: func(context.Context, string) ([]net.IP, error) { return []net.IP{net.ParseIP("8.8.8.8")}, nil },
		Run: func(ctx context.Context, allow, argv []string, out *os.File) (int, error) {
			*runs++
			if bodies != nil && len(argv) == 7 {
				if b, err := base64.StdEncoding.DecodeString(argv[6]); err == nil {
					*bodies = append(*bodies, string(b))
				}
			}
			fmt.Fprint(out, "{\"status\":200,\"type\":\"application/json\"}\n"+
				`{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"found"}]}}`)
			return 0, nil
		}}
}

func hasToolNamed(a *agent.Agent, name string) bool {
	for _, tl := range a.Tools() {
		if tl.Name == name {
			return true
		}
	}
	return false
}

// web_search exists with a searcher and is gone when web-search is off or
// web is off.
func TestWebSearchToolPresence(t *testing.T) {
	var n int
	f := fakeSearchFetcher(&n, nil)
	s := web.NewSearcher([]string{"exa", "parallel"}, f, nil)
	a, _ := webAgent(t, agent.WebConfig{Fetch: f, Search: s}, script(t))
	if !hasToolNamed(a, "web_search") {
		t.Fatal("web_search missing with the default backends")
	}
	// web-search = off gives no searcher, so no tool
	a, _ = webAgent(t, agent.WebConfig{Fetch: f, Search: web.NewSearcher(nil, f, nil)}, script(t))
	if hasToolNamed(a, "web_search") {
		t.Fatal("web_search present with web-search = off")
	}
	// web = off removes it too
	a, _ = webAgent(t, agent.WebConfig{Off: true, Fetch: f, Search: s}, script(t))
	if hasToolNamed(a, "web_search") {
		t.Fatal("web_search present with web = off")
	}
}

// When every backend host is in web-allow the call runs without asking, the
// default numResults reaches the request, and the answer comes back wrapped.
func TestWebSearchAutoApproved(t *testing.T) {
	var n int
	var bodies []string
	f := fakeSearchFetcher(&n, &bodies)
	prov := script(t,
		provider.MockResponse{ToolCalls: []provider.ToolCall{call("1", "web_search", map[string]any{"query": "go generics"})}},
		provider.MockResponse{Text: "done"})
	a, tx := webAgent(t, agent.WebConfig{Allow: []string{"mcp.exa.ai", "search.parallel.ai"}, Fetch: f,
		Search: web.NewSearcher([]string{"exa", "parallel"}, f, nil)}, prov)
	if err := a.Send("go"); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	if len(a.Pending()) != 0 {
		t.Fatalf("asked although every host is in web-allow: %+v", a.Pending())
	}
	if n != 1 || len(bodies) != 1 {
		t.Fatalf("runs %d, bodies %d", n, len(bodies))
	}
	if !strings.Contains(bodies[0], `"numResults":8`) || !strings.Contains(bodies[0], "go generics") {
		t.Errorf("body %s", bodies[0])
	}
	res := tx.find("tool_result")
	if len(res) != 1 || res[0]["ok"] != true {
		t.Errorf("results %v", res)
	}
}

// A host outside web-ask holds the call: class network, the query in the
// summary, and nothing runs until it is answered.
func TestWebSearchApprovalHeld(t *testing.T) {
	var n int
	f := fakeSearchFetcher(&n, nil)
	prov := script(t,
		provider.MockResponse{ToolCalls: []provider.ToolCall{call("1", "web_search", map[string]any{"query": "secret query"})}},
		provider.MockResponse{Text: "done"})
	// only exa is allow-listed; parallel is tried after it, so it asks
	a, tx := webAgent(t, agent.WebConfig{Allow: []string{"mcp.exa.ai"}, Fetch: f,
		Search: web.NewSearcher([]string{"exa", "parallel"}, f, nil)}, prov)
	if err := a.Send("go"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(a.Pending()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("no approval asked")
		}
		time.Sleep(5 * time.Millisecond)
	}
	p := a.Pending()[0]
	if p.Class != "network" || p.Tool != "web_search" || !strings.Contains(p.Summary, "secret query") {
		t.Fatalf("pending %+v", p)
	}
	if n != 0 {
		t.Fatalf("the cell ran before the answer: %d", n)
	}
	if err := a.Answer(p.ID, "deny", "", ""); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	if n != 0 {
		t.Errorf("denied search started a cell: %d", n)
	}
	res := tx.find("tool_result")
	if len(res) != 1 || res[0]["ok"] != false {
		t.Errorf("results %v", res)
	}
}

// numResults is bounded and the query must not be empty; a bad argument is
// a failed tool result, a good one runs.
func TestWebSearchArguments(t *testing.T) {
	var n int
	var bodies []string
	f := fakeSearchFetcher(&n, &bodies)
	prov := script(t,
		provider.MockResponse{ToolCalls: []provider.ToolCall{
			call("1", "web_search", map[string]any{"query": "q", "numResults": 21})}},
		provider.MockResponse{ToolCalls: []provider.ToolCall{
			call("2", "web_search", map[string]any{"query": "", "numResults": 8})}},
		provider.MockResponse{ToolCalls: []provider.ToolCall{
			call("3", "web_search", map[string]any{"query": "q", "numResults": 5})}},
		provider.MockResponse{Text: "done"})
	a, tx := webAgent(t, agent.WebConfig{Allow: []string{"mcp.exa.ai"}, Fetch: f,
		Search: web.NewSearcher([]string{"exa"}, f, nil)}, prov)
	if err := a.Send("go"); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	res := tx.find("tool_result")
	if len(res) != 3 {
		t.Fatalf("results %v", res)
	}
	if res[0]["ok"] != false || !strings.Contains(fmt.Sprint(res[0]["summary"]), "numResults") {
		t.Errorf("numResults cap: %v", res[0])
	}
	if res[1]["ok"] != false || !strings.Contains(fmt.Sprint(res[1]["summary"]), "query") {
		t.Errorf("empty query: %v", res[1])
	}
	if res[2]["ok"] != true {
		t.Errorf("valid call: %v", res[2])
	}
	if n != 1 || len(bodies) != 1 || !strings.Contains(bodies[0], `"numResults":5`) {
		t.Errorf("runs %d bodies %v", n, bodies)
	}
}
