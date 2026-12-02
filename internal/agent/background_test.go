// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package agent_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/JunoVM/junocode/internal/agent"
	"github.com/JunoVM/junocode/internal/agent/agenttest"
	"github.com/JunoVM/junocode/internal/provider"
)

// bgAgent is an agent whose sandbox runs commands on the host.
func bgAgent(t *testing.T) *agent.Agent {
	t.Helper()
	ws := t.TempDir()
	l := agenttest.Local{Dir: ws}
	return agent.New(agent.Config{Workspace: ws, CheckpointDir: t.TempDir(), SB: l, Spawner: l})
}

// bgRun starts a background bash call the way the model would.
func bgRun(t *testing.T, a *agent.Agent, args string) string {
	t.Helper()
	class, _, run, err := a.Prepare("bash", "bg", args)
	if err != nil {
		t.Fatal(err)
	}
	if class != "run" {
		t.Fatalf("approval class = %q, want run", class)
	}
	out, err := run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// jobAction runs one jobs call and returns its result.
func jobAction(t *testing.T, a *agent.Agent, args string) (string, error) {
	t.Helper()
	_, _, run, err := a.Prepare("jobs", "j", args)
	if err != nil {
		return "", err
	}
	return run(context.Background())
}

// waitJob polls a job's output until it holds want.
func waitJob(t *testing.T, a *agent.Agent, id int, want string) string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		out, err := jobAction(t, a, fmt.Sprintf(`{"action":"output","job":%d}`, id))
		if err == nil && strings.Contains(out, want) {
			return out
		}
		<-waitTick()
	}
	t.Fatalf("job %d never showed %q", id, want)
	return ""
}

// jobText is a job result's output section, past its status line (the
// status line quotes the command, so a marker word is only in there).
func jobText(out string) string {
	if i := strings.Index(out, "\n"); i >= 0 {
		return out[i:]
	}
	return ""
}

// A background job starts at once, keeps its output and is listed finished.
func TestBackgroundJobLifecycle(t *testing.T) {
	a := bgAgent(t)
	defer a.Close()
	start := bgRun(t, a, `{"command":"echo hello; echo world","background":true}`)
	if !strings.HasPrefix(start, "job 1 started: echo hello; echo world") {
		t.Fatalf("start = %q", start)
	}
	out := waitJob(t, a, 1, "exit 0 after")
	if body := jobText(out); !strings.Contains(body, "hello") || !strings.Contains(body, "world") {
		t.Fatalf("output = %q", out)
	}
	list, err := jobAction(t, a, `{"action":"list"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(list, "1 exit 0 after") || !strings.Contains(list, "echo hello; echo world") {
		t.Fatalf("list = %q", list)
	}
}

// The job outlives the context of the call that started it, so it runs on
// after the turn ends.
func TestBackgroundJobSurvivesCallContext(t *testing.T) {
	a := bgAgent(t)
	defer a.Close()
	ctx, cancel := context.WithCancel(context.Background())
	_, _, run, err := a.Prepare("bash", "bg", `{"command":"sleep 0.3; echo survived","background":true}`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run(ctx); err != nil {
		t.Fatal(err)
	}
	cancel() // the turn ends while the job runs
	out := waitJob(t, a, 1, "exit 0")
	if body := jobText(out); !strings.Contains(body, "survived") {
		t.Fatalf("output = %q", out)
	}
}

// kill stops a running job and says that it did.
func TestBackgroundJobKill(t *testing.T) {
	a := bgAgent(t)
	defer a.Close()
	bgRun(t, a, `{"command":"exec sleep 30","background":true}`)
	out, err := jobAction(t, a, `{"action":"kill","job":1}`)
	if err != nil || !strings.Contains(out, "job 1 killed after") {
		t.Fatalf("kill = %q, %v", out, err)
	}
	if got := waitJob(t, a, 1, "killed after"); strings.Contains(got, "exit 0") {
		t.Fatalf("killed job reports a clean exit: %q", got)
	}
	// a second kill is a no-op with a clear answer
	if out, err := jobAction(t, a, `{"action":"kill","job":1}`); err != nil || !strings.Contains(out, "already finished") {
		t.Fatalf("kill again = %q, %v", out, err)
	}
}

// A timeout passed with the job still applies.
func TestBackgroundJobTimeout(t *testing.T) {
	a := bgAgent(t)
	defer a.Close()
	bgRun(t, a, `{"command":"exec sleep 30","background":true,"timeout":1000}`)
	out := waitJob(t, a, 1, "timed out after 1s")
	if !strings.HasPrefix(out, "job 1 timed out after 1s") {
		t.Fatalf("output = %q", out)
	}
}

// jobs refuses unknown ids and bad arguments.
func TestBackgroundJobUnknown(t *testing.T) {
	a := bgAgent(t)
	defer a.Close()
	if out, err := jobAction(t, a, `{"action":"list"}`); err != nil || out != "no background jobs" {
		t.Fatalf("list = %q, %v", out, err)
	}
	if _, _, _, err := a.Prepare("jobs", "x", `{"action":"output"}`); err == nil || !strings.Contains(err.Error(), "needs job") {
		t.Fatalf("output without job: %v", err)
	}
	if _, _, _, err := a.Prepare("jobs", "x", `{"action":"explode"}`); err == nil {
		t.Fatal("bad action accepted")
	}
	if out, err := jobAction(t, a, `{"action":"output","job":7}`); err == nil || !strings.Contains(err.Error(), "no background job 7") {
		t.Fatalf("output 7 = %q, %v", out, err)
	}
	if out, err := jobAction(t, a, `{"action":"kill","job":7}`); err == nil || !strings.Contains(err.Error(), "no background job 7") {
		t.Fatalf("kill 7 = %q, %v", out, err)
	}
	if out, err := jobAction(t, a, `{"action":"list","job":1}`); err == nil {
		t.Fatalf("list with job = %q, %v", out, err)
	}
}

// With maxJobs running, one more is refused until some end or are killed.
func TestBackgroundJobLimit(t *testing.T) {
	a := bgAgent(t)
	defer a.Close()
	for i := 0; i < 10; i++ {
		bgRun(t, a, `{"command":"exec sleep 30","background":true}`)
	}
	_, _, run, err := a.Prepare("bash", "bg11", `{"command":"true","background":true}`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run(context.Background()); err == nil || !strings.Contains(err.Error(), "still running") {
		t.Fatalf("11th job: %v", err)
	}
	// killing one makes room
	if out, err := jobAction(t, a, `{"action":"kill","job":1}`); err != nil || !strings.Contains(out, "killed after") {
		t.Fatalf("kill = %q, %v", out, err)
	}
	if start := bgRun(t, a, `{"command":"true","background":true}`); !strings.HasPrefix(start, "job 11 started") {
		t.Fatalf("start = %q", start)
	}
}

// Finished jobs are dropped, oldest first, before a new one is refused.
func TestBackgroundJobPrunesFinished(t *testing.T) {
	a := bgAgent(t)
	defer a.Close()
	for i := 0; i < 10; i++ {
		bgRun(t, a, `{"command":"true","background":true}`)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		list, err := jobAction(t, a, `{"action":"list"}`)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Count(list, "exit 0 after") == 10 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("jobs never finished: %q", list)
		}
		<-waitTick()
	}
	if start := bgRun(t, a, `{"command":"true","background":true}`); !strings.HasPrefix(start, "job 11 started") {
		t.Fatalf("start = %q", start)
	}
	if out, err := jobAction(t, a, `{"action":"output","job":1}`); err == nil {
		t.Fatalf("the oldest finished job was kept: %q", out)
	}
	if out, err := jobAction(t, a, `{"action":"output","job":11}`); err != nil || !strings.Contains(out, "job 11") {
		t.Fatalf("job 11 = %q, %v", out, err)
	}
}

// The wiring through the loop: bash background=true, then jobs list.
func TestBackgroundJobsThroughLoop(t *testing.T) {
	ws := t.TempDir()
	prov := script(t,
		provider.MockResponse{ToolCalls: []provider.ToolCall{
			call("1", "bash", map[string]any{"command": "echo via-loop", "background": true}),
		}},
		provider.MockResponse{ToolCalls: []provider.ToolCall{
			call("2", "jobs", map[string]any{"action": "list"}),
		}},
		provider.MockResponse{Text: "done"})
	a, tx := newAgent(t, ws, prov, map[string]string{"run": "allow"})
	if err := a.Send("start it"); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	rs := tx.find("tool_result")
	if len(rs) != 2 {
		t.Fatalf("results = %d", len(rs))
	}
	if rs[0]["ok"] != true {
		t.Fatalf("bash background failed: %v", rs[0])
	}
	if s, _ := rs[0]["summary"].(string); !strings.HasPrefix(s, "job 1 started: echo via-loop") {
		t.Fatalf("start summary = %q", s)
	}
	if rs[1]["ok"] != true {
		t.Fatalf("jobs failed: %v", rs[1])
	}
	if s, _ := rs[1]["summary"].(string); !strings.Contains(s, "1 ") || !strings.Contains(s, "echo via-loop") {
		t.Fatalf("list summary = %q", s)
	}
}
