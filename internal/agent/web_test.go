// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package agent_test

import (
	"context"
	"fmt"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/JunoVM/junocode/internal/agent"
	"github.com/JunoVM/junocode/internal/agent/agenttest"
	"github.com/JunoVM/junocode/internal/provider"
	"github.com/JunoVM/junocode/internal/web"
)

func webAgent(t *testing.T, wc agent.WebConfig, prov provider.Provider) (*agent.Agent, *txLog) {
	tx := &txLog{}
	l := agenttest.Local{Dir: t.TempDir()}
	return agent.New(agent.Config{Workspace: l.Dir, CheckpointDir: t.TempDir(), Prov: prov,
		SB: l, Spawner: l, Tx: tx, Web: wc}), tx
}

func fakeFetcher(runs *int) *web.Fetcher {
	return &web.Fetcher{Exe: "x",
		Resolve: func(context.Context, string) ([]net.IP, error) { return []net.IP{net.ParseIP("8.8.8.8")}, nil },
		Run: func(ctx context.Context, allow, argv []string, out *os.File) (int, error) {
			*runs++
			if strings.HasSuffix(argv[3], "/robots.txt") {
				fmt.Fprint(out, "{\"status\":404}\n")
			} else {
				fmt.Fprint(out, "{\"status\":200,\"type\":\"text/plain\"}\nbody")
			}
			return 0, nil
		}}
}

func hasTool(a *agent.Agent) bool {
	for _, tl := range a.Tools() {
		if tl.Name == "web_fetch" {
			return true
		}
	}
	return false
}

func TestWebOff(t *testing.T) {
	var n int
	a, _ := webAgent(t, agent.WebConfig{Off: true, Fetch: fakeFetcher(&n)}, script(t))
	if hasTool(a) {
		t.Fatal("web_fetch present with web = off")
	}
	a, _ = webAgent(t, agent.WebConfig{Fetch: fakeFetcher(&n)}, script(t))
	if !hasTool(a) {
		t.Fatal("web_fetch missing")
	}
}

func TestWebApproval(t *testing.T) {
	var n int
	prov := script(t,
		provider.MockResponse{ToolCalls: []provider.ToolCall{call("1", "web_fetch", map[string]any{"url": "https://docs.example.org/a"})}},
		provider.MockResponse{ToolCalls: []provider.ToolCall{call("2", "web_fetch", map[string]any{"url": "https://other.test/b"})}},
		provider.MockResponse{ToolCalls: []provider.ToolCall{call("3", "web_fetch", map[string]any{"url": "http://127.0.0.1/c"})}},
		provider.MockResponse{Text: "done"})
	a, tx := webAgent(t, agent.WebConfig{Allow: []string{"example.org"}, Fetch: fakeFetcher(&n)}, prov)
	if err := a.Send("go"); err != nil {
		t.Fatal(err)
	}
	// the allow-listed host runs without asking; the other one is held
	deadline := time.Now().Add(5 * time.Second)
	for len(a.Pending()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("no approval asked for other.test")
		}
		time.Sleep(5 * time.Millisecond)
	}
	p := a.Pending()[0]
	if p.Class != "network" || p.Tool != "web_fetch" || !strings.Contains(p.Summary, "other.test") || n != 2 {
		t.Fatalf("pending %+v, cell runs %d", p, n)
	}
	if err := a.Answer(p.ID, "deny", "", ""); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	if n != 2 {
		t.Errorf("denied or refused fetch started a cell: %d", n)
	}
	res := tx.find("tool_result")
	if len(res) != 3 || res[0]["ok"] != true || res[1]["ok"] != false || res[2]["ok"] != false {
		t.Errorf("results %v", res)
	}
	if !strings.Contains(fmt.Sprint(res[2]["summary"]), "private") {
		t.Errorf("private literal: %v", res[2])
	}
}

func TestWebCrawl(t *testing.T) {
	var n int
	a, _ := webAgent(t, agent.WebConfig{Fetch: fakeFetcher(&n)}, script(t))
	for _, tl := range a.Tools() {
		if tl.Name == "web_crawl" {
			t.Fatal("web_crawl present with web-crawl = off")
		}
	}
	prov := script(t,
		provider.MockResponse{ToolCalls: []provider.ToolCall{call("1", "web_crawl", map[string]any{"seed": "https://docs.example.org/", "depth": 0})}},
		provider.MockResponse{Text: "done"})
	a, tx := webAgent(t, agent.WebConfig{Crawl: true, Allow: []string{"example.org"}, Fetch: fakeFetcher(&n)}, prov)
	if err := a.Send("go"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(a.Pending()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("web-allow host crawled without asking")
		}
		time.Sleep(5 * time.Millisecond)
	}
	p := a.Pending()[0]
	if p.Class != "network" || p.Tool != "web_crawl" || !strings.Contains(p.Summary, ".junocode/crawl/docs.example.org") {
		t.Fatalf("pending %+v", p)
	}
	if err := a.Answer(p.ID, "approve", "", ""); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	res := tx.find("tool_result")
	if len(res) != 1 || res[0]["ok"] != true || !strings.Contains(fmt.Sprint(res[0]["summary"]), "crawled 1 pages") || strings.Contains(fmt.Sprint(res[0]["summary"]), "body") {
		t.Fatalf("results %v", res)
	}
}
