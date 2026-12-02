// Copyright 2026, Dario Casalinuovo.
// SPDX-License-Identifier: LGPL-2.1-or-later

package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

// maxJobs is how many background jobs an agent keeps: a finished one is
// dropped, oldest first, before a new one is refused.
const maxJobs = 10

// bgJob is one background bash command. Its context is the agent's, not a
// turn's, so the job outlives the call that started it and the turn around
// it; only kill or the end of the session stops it early. Its output is
// copied into a capped buffer while it runs.
type bgJob struct {
	id      int
	desc    string
	timeout int // seconds of timeout(1), 0 = none
	started time.Time
	ended   time.Time
	cancel  context.CancelFunc

	mu     sync.Mutex
	buf    capBuf
	done   bool
	killed bool
	code   int
	err    error
}

// statusLocked is the job's state as one fragment: "running 12s", "exit 0
// after 3s", "killed after 12s", "timed out after 60s" or "failed after ...".
// The caller holds j.mu.
func (j *bgJob) statusLocked() string {
	span := time.Since(j.started)
	if !j.ended.IsZero() {
		span = j.ended.Sub(j.started)
	}
	span = span.Round(time.Second)
	switch {
	case !j.done:
		return "running " + span.String()
	case j.killed:
		return fmt.Sprintf("killed after %s", span)
	case j.err != nil:
		return fmt.Sprintf("failed after %s: %v", span, j.err)
	case j.timeout > 0 && j.code == 124:
		return fmt.Sprintf("timed out after %ds", j.timeout)
	default:
		return fmt.Sprintf("exit %d after %s", j.code, span)
	}
}

func (j *bgJob) status() string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.statusLocked()
}

// jobSink is a job's output buffer as the io.Copy target of its pipe.
type jobSink struct{ j *bgJob }

func (s jobSink) Write(p []byte) (int, error) {
	s.j.mu.Lock()
	defer s.j.mu.Unlock()
	return s.j.buf.Write(p)
}

// startJob runs argv through exec on a context of its own and returns as
// soon as the job is registered: the output is copied into the job's buffer
// while it runs, and callCtx only decides whether starting is still wanted
// (a cancelled turn starts nothing, but does not stop what runs).
func (a *Agent) startJob(callCtx context.Context, desc string, argv []string, max, timeout int,
	exec func(context.Context, []string, *os.File) (int, error)) (string, error) {
	if err := callCtx.Err(); err != nil {
		return "", err
	}
	r, w, err := os.Pipe()
	if err != nil {
		return "", err
	}
	base := a.bgCtx
	if base == nil {
		base = context.Background()
	}
	ctx, cancel := context.WithCancel(base)
	j := &bgJob{desc: oneLine(desc, 120), timeout: timeout, started: time.Now(), cancel: cancel, buf: capBuf{max: max}}
	a.mu.Lock()
	if a.jobs == nil {
		a.jobs = map[int]*bgJob{}
	}
	for len(a.jobs) >= maxJobs {
		var old *bgJob
		for _, x := range a.jobs {
			x.mu.Lock()
			fin := x.done
			x.mu.Unlock()
			if fin && (old == nil || x.id < old.id) {
				old = x
			}
		}
		if old == nil {
			n := len(a.jobs)
			a.mu.Unlock()
			cancel()
			r.Close()
			w.Close()
			return "", fmt.Errorf("%d background jobs are still running: kill some with jobs before starting another", n)
		}
		delete(a.jobs, old.id)
	}
	a.nJob++
	j.id = a.nJob
	a.jobs[j.id] = j
	a.mu.Unlock()
	readerDone := make(chan struct{})
	go func() { // the buffer fills until every writer of the pipe is gone
		defer close(readerDone)
		defer r.Close()
		io.Copy(jobSink{j}, r)
	}()
	go func() {
		code, err := exec(ctx, argv, w)
		w.Close()
		r.SetReadDeadline(time.Now().Add(time.Second)) // a grandchild may keep the pipe open (see capture)
		<-readerDone
		j.mu.Lock()
		j.code, j.err, j.done, j.ended = code, err, true, time.Now()
		j.mu.Unlock()
	}()
	return fmt.Sprintf("job %d started: %s\nit runs until it finishes or you kill it; the jobs tool lists it, "+
		"returns its output (action=output) and stops it (action=kill)", j.id, j.desc), nil
}

// jobList is one line per job, oldest first.
func (a *Agent) jobList() string {
	a.mu.Lock()
	list := make([]*bgJob, 0, len(a.jobs))
	for _, j := range a.jobs {
		list = append(list, j)
	}
	a.mu.Unlock()
	if len(list) == 0 {
		return "no background jobs"
	}
	sort.Slice(list, func(i, k int) bool { return list[i].id < list[k].id })
	var b strings.Builder
	for _, j := range list {
		fmt.Fprintf(&b, "%d %s: %s\n", j.id, j.status(), j.desc)
	}
	return strings.TrimRight(b.String(), "\n")
}

// jobOutput is one job's status and its output from byte offset after on.
// The last line gives the total, so the next read can pass it as after and
// see only what follows.
func (a *Agent) jobOutput(id, after int) (string, error) {
	a.mu.Lock()
	j := a.jobs[id]
	a.mu.Unlock()
	if j == nil {
		return "", fmt.Errorf("no background job %d; jobs lists them", id)
	}
	j.mu.Lock()
	text, note := j.buf.since(after)
	total := int(j.buf.total)
	head := fmt.Sprintf("job %d %s: %s", j.id, j.statusLocked(), j.desc)
	j.mu.Unlock()
	var b strings.Builder
	b.WriteString(head)
	if note != "" {
		b.WriteString("\n" + note)
	}
	switch {
	case text != "":
		b.WriteString("\n" + text)
	case total == 0:
		b.WriteString("\n(no output yet)")
	default:
		b.WriteString("\n(no new output)")
	}
	if total > 0 {
		fmt.Fprintf(&b, "\n[%d bytes total; after=%d reads only what follows]", total, total)
	}
	return b.String(), nil
}

// jobKill stops a job and waits briefly for it to be gone, so the answer
// says what happened rather than what was asked for.
func (a *Agent) jobKill(ctx context.Context, id int) (string, error) {
	a.mu.Lock()
	j := a.jobs[id]
	a.mu.Unlock()
	if j == nil {
		return "", fmt.Errorf("no background job %d; jobs lists them", id)
	}
	j.mu.Lock()
	done := j.done
	if !done {
		j.killed = true
	}
	j.mu.Unlock()
	if done {
		return fmt.Sprintf("job %d already finished: %s", id, j.status()), nil
	}
	j.cancel()
	deadline := time.Now().Add(2 * time.Second)
	for !done && time.Now().Before(deadline) && ctx.Err() == nil {
		time.Sleep(5 * time.Millisecond)
		j.mu.Lock()
		done = j.done
		j.mu.Unlock()
	}
	if !done {
		return fmt.Sprintf("job %d: kill sent; it has not stopped yet (jobs output will show when it does)", id), nil
	}
	return fmt.Sprintf("job %d %s: %s", id, j.status(), j.desc), nil
}

// jobsTool follows up bash with background=true.
func (a *Agent) jobsTool() *tool {
	return &tool{
		name: "jobs",
		desc: "Background bash jobs (bash with background=true). action=list (default) shows id, state, command. " +
			"action=output reads a job's output from byte offset after; the last line gives the next offset. action=kill stops it. " +
			"Jobs outlive the turn; they end on exit, kill or session end.",
		schema: `{"type":"object","additionalProperties":false,"properties":{` +
			`"action":{"type":"string","enum":["list","output","kill"]},` +
			`"job":{"type":"integer","description":"the id the start reported"},` +
			`"after":{"type":"integer","description":"byte offset where the last read ended"}},"required":[]}`,
		prepare: func(ctx context.Context, id string, raw json.RawMessage) (string, string, func(context.Context) (string, error), error) {
			var r struct {
				Action string `json:"action"`
				Job    int    `json:"job"`
				After  int    `json:"after"`
			}
			if err := parse(raw, &r); err != nil {
				return "", "", nil, err
			}
			switch r.Action {
			case "", "list":
				if r.Job != 0 || r.After != 0 {
					return "", "", nil, fmt.Errorf("job and after belong to action output or kill")
				}
				return "", "", func(context.Context) (string, error) { return a.jobList(), nil }, nil
			case "output":
				if r.Job < 1 {
					return "", "", nil, fmt.Errorf("output needs job, the id the start reported")
				}
				if r.After < 0 {
					return "", "", nil, fmt.Errorf("after must be 0 or a byte offset")
				}
				return "", "", func(context.Context) (string, error) { return a.jobOutput(r.Job, r.After) }, nil
			case "kill":
				if r.Job < 1 {
					return "", "", nil, fmt.Errorf("kill needs job, the id the start reported")
				}
				return "", "", func(ctx context.Context) (string, error) { return a.jobKill(ctx, r.Job) }, nil
			default:
				return "", "", nil, fmt.Errorf("action must be list, output or kill")
			}
		},
	}
}
