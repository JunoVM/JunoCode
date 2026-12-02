// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package provider

// Integration test: drives Route through a real helper cell against a local
// HTTPS upstream. Needs juno (JUNO_BIN); run with JUNOCODE_IT=1 (make test-it).

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JunoVM/JunoVM/go"
)

type seen struct {
	auth string
	body []byte
}

func TestRouteEndToEnd(t *testing.T) {
	if os.Getenv("JUNOCODE_IT") != "1" {
		t.Skip("set JUNOCODE_IT=1 (needs juno, see make test-it)")
	}
	if os.Getenv("JUNO_BIN") == "" {
		t.Fatal("JUNO_BIN is not set")
	}
	base := os.TempDir()
	if len(base) > 24 {
		base = "/tmp"
	}
	tmp, err := os.MkdirTemp(base, "jr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(tmp) })
	for k, v := range map[string]string{"XDG_RUNTIME_DIR": "xr", "XDG_DATA_HOME": "xd", "XDG_CONFIG_HOME": "xc",
		"JUNO_RUNTIME_DIR": "jr", "JUNO_DATA_DIR": "jd", "TMPDIR": "tmp"} {
		p := filepath.Join(tmp, v)
		os.MkdirAll(p, 0o700)
		t.Setenv(k, p)
	}

	var mu sync.Mutex
	var got []seen
	up := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		got = append(got, seen{r.Header.Get("Authorization"), b})
		mu.Unlock()
		if r.URL.Path != "/v1/chat/completions" {
			http.Error(w, "bad path "+r.URL.Path, 404)
			return
		}
		sum := sha256.Sum256(b)
		fmt.Fprintf(w, `{"choices":[{"message":{"content":"%x"}}],"usage":{"prompt_tokens":321,"completion_tokens":12,"prompt_tokens_details":{"cached_tokens":300}}}`, sum)
	}))
	caPEM, srvCert := testPKI(t)
	up.TLS = &tls.Config{Certificates: []tls.Certificate{srvCert}}
	up.Config.ErrorLog = log.New(os.Stderr, "UP ", 0)
	up.StartTLS()
	defer up.Close()
	// the proxy reads the CA inside the cell's mount view, where /tmp is private
	cad, err := os.MkdirTemp(".", "ca")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(cad) })
	ca, _ := filepath.Abs(filepath.Join(cad, "ca.pem"))
	os.WriteFile(ca, caPEM, 0o644)
	t.Setenv("JUNO_TEST_ROUTE_CA", ca)

	secret := fmt.Sprintf("Bearer sk-test-%d", time.Now().UnixNano())
	sd := filepath.Join(tmp, "secrets")
	os.MkdirAll(sd, 0o700)
	if err := os.WriteFile(filepath.Join(sd, "apikey"), []byte(secret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	masked, _ := filepath.EvalSymlinks(sd)

	r := &Route{Juno: &junogo.Juno{}, Cell: "jc-routetest", Name: "llm", Base: up.URL + "/v1", Secret: "apikey",
		Header: "Authorization", SecretsDir: sd, MemFallback: "rlimit", Masks: []string{masked}}
	t.Cleanup(r.Close)

	payload := strings.Repeat("0123456789abcdef", 12288) // 192 KiB
	o := NewOpenAI(r.BaseURL(), "m", r.Client())
	req := Request{Messages: []Message{{Role: "user", Content: payload}}}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	resp, err := o.Complete(ctx, req)
	if err != nil {
		lg, _ := exec.Command(os.Getenv("JUNO_BIN"), "logs", "jc-routetest").CombinedOutput()
		t.Fatal(err, string(lg))
	}

	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 {
		t.Fatalf("upstream saw %d requests", len(got))
	}
	if len(got[0].body) < 64<<10 {
		t.Fatalf("body only %d bytes", len(got[0].body))
	}
	var m struct {
		Messages []struct{ Content string } `json:"messages"`
	}
	if err := json.Unmarshal(got[0].body, &m); err != nil || len(m.Messages) != 1 || m.Messages[0].Content != payload {
		t.Fatalf("body not intact: %v", err)
	}
	if want := fmt.Sprintf("%x", sha256.Sum256(got[0].body)); resp.Text != want {
		t.Fatalf("reply hash %q, want %q", resp.Text, want)
	}
	if got[0].auth != secret {
		t.Fatal("secret header was not injected")
	}
	if resp.Usage == nil || *resp.Usage != (Usage{Prompt: 321, Completion: 12, Cached: 300}) {
		t.Fatalf("usage %+v", resp.Usage)
	}

	// the cell must not see the secret: not the file, not its environment
	out := filepath.Join(tmp, "cellout")
	f, _ := os.Create(out)
	cl, err := junogo.Dial("jc-routetest")
	if err != nil {
		t.Fatal(err)
	}
	devnull, _ := os.Open(os.DevNull)
	cl.Exec(ctx, []string{"bash", "-c", "cat " + filepath.Join(masked, "apikey") + "; env; cat /proc/*/environ /proc/*/cmdline"}, devnull, f, f)
	f.Close()
	b, _ := os.ReadFile(out)
	if bytes.Contains(b, []byte(strings.TrimPrefix(secret, "Bearer "))) {
		t.Fatal("the cell can see the secret")
	}
}

// testPKI returns a throwaway CA (PEM) and a server certificate for 127.0.0.1.
func testPKI(t *testing.T) ([]byte, tls.Certificate) {
	ck, _ := rsa.GenerateKey(rand.Reader, 2048)
	ct := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "junotest-ca"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(48 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	cd, err := x509.CreateCertificate(rand.Reader, ct, ct, &ck.PublicKey, ck)
	if err != nil {
		t.Fatal(err)
	}
	ca, _ := x509.ParseCertificate(cd)
	sk, _ := rsa.GenerateKey(rand.Reader, 2048)
	st := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "127.0.0.1"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(48 * time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	sd, err := x509.CreateCertificate(rand.Reader, st, ca, &sk.PublicKey, ck)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cd}),
		tls.Certificate{Certificate: [][]byte{sd}, PrivateKey: sk}
}
