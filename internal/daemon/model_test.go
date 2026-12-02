// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package daemon

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/JunoVM/junocode/internal/agent"
	"github.com/JunoVM/junocode/internal/agent/agenttest"
	"github.com/JunoVM/junocode/internal/proto"
	"github.com/JunoVM/junocode/internal/store"
)

func TestSetModelAndModelsList(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"data":[{"id":"live1"}]}`)
	}))
	defer srv.Close()
	cf := filepath.Join(t.TempDir(), "config")
	os.WriteFile(cf, []byte("provider = mock\nprofile.loc.type = openai\nprofile.loc.base-url = "+srv.URL+"\nprofile.loc.models = m1\n"+
		"profile.an.preset = anthropic\nprofile.an.models = claude-x\ndefault-model = loc/m1\n"), 0o600)
	cfg, err := store.LoadConfig(cf)
	if err != nil {
		t.Fatal(err)
	}
	s, dirs := startServer(t, cfg, func(s *Server) {
		s.env.NewSandbox = func(id, cwd string) (agent.Sandbox, agent.Spawner) {
			l := agenttest.Local{Dir: cwd}
			return l, l
		}
	})
	ws := t.TempDir()
	c, err := proto.Dial(dirs.Socket())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r, _, err := c.Call(proto.Request{Op: "models.list"})
	if err != nil || r.Default != "loc/m1" || len(r.Models) != 3 {
		t.Fatalf("%+v %v", r, err)
	}
	var loc []string
	for _, p := range r.Models {
		if p.Name == "loc" {
			loc = p.Models
			if !p.Local {
				t.Error("loc not local")
			}
		}
	}
	if strings.Join(loc, ",") != "m1,live1" {
		t.Fatalf("%v", loc)
	}
	cr, _, err := c.Call(proto.Request{Op: "session.create", Kind: "agent", Cwd: ws})
	if err != nil {
		t.Skip("cannot create an agent session here:", err)
	}
	id := cr.Session.ID
	if cr.Session.Model != "loc/m1" {
		t.Fatalf("start model %q", cr.Session.Model)
	}
	sr, _, err := c.Call(proto.Request{Op: "session.set_model", Session: id, Model: "an/claude-x"})
	if err != nil || sr.Session.Model != "an/claude-x" {
		t.Fatalf("%+v %v", sr, err)
	}
	if m := dirs.LoadMetas(); len(m) != 1 || m[0].Model != "an/claude-x" {
		t.Fatalf("meta %+v", m)
	}
	for _, bad := range []string{"nope/x", ""} {
		_, _, err := c.Call(proto.Request{Op: "session.set_model", Session: id, Model: bad})
		if pe, ok := err.(*proto.Error); !ok || pe.Code != proto.ErrInvalid {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if _, _, err := c.Call(proto.Request{Op: "session.set_model", Session: "deadbeef", Model: "an/x"}); err == nil {
		t.Error("unknown session accepted")
	}
	if in := s.lookup(id).Info(); in.Model != "an/claude-x" {
		t.Fatalf("%q", in.Model)
	}
}
