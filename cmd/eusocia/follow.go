package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/journal"
	"github.com/odvcencio/eusocia/programstatus"
	"github.com/odvcencio/eusocia/target/local"
)

// automaticTerminal keeps terminal controls out of pipes, CLI JSON and logs.
func automaticTerminal(w io.Writer) io.Writer {
	f, ok := w.(*os.File)
	if !ok || os.Getenv("REX_BLOCK") == "" || os.Getenv("TERM") == "dumb" {
		return nil
	}
	info, err := f.Stat()
	if err != nil || info.Mode()&os.ModeCharDevice == 0 {
		return nil
	}
	return f
}

func startTerminalStatus(stderr io.Writer) func(eusocia.Receipt, error) {
	w := automaticTerminal(stderr)
	if w == nil {
		return func(eusocia.Receipt, error) {}
	}
	_ = (programstatus.Record{App: "eusocia", State: "working"}).WriteOSC(w)
	return func(r eusocia.Receipt, err error) {
		rec := programstatus.Record{App: "eusocia", State: "error"}
		switch {
		case errors.Is(err, local.ErrInterrupted) || errors.Is(err, context.Canceled) || r.Status == journal.StatusCanceled:
			rec.State = "idle"
		case err == nil && r.Status == journal.StatusWaiting:
			// The command exits here. A blocked report lives only while a watcher does.
			rec.State = "done"
			rec.Message = "Run suspended. Check eusocia status."
		case err == nil && r.Succeeded:
			rec.State = "done"
		}
		_ = rec.WriteOSC(w)
	}
}

// Follow mode deliberately omits raw commands, labels, paths, wait messages,
// signal names, secret handles, results and event payloads.
type liveStatus struct {
	programstatus.Record
	RunID     string `json:"run_id"`
	Status    string `json:"status"`
	Revision  string `json:"revision"`
	Completed int    `json:"completed"`
	InFlight  int    `json:"in_flight"`
	Waiting   int    `json:"waiting"`
	Approvals int    `json:"approvals"`
}

func summarizeRun(st *journal.RunState, active bool, now time.Time) liveStatus {
	s := liveStatus{Record: programstatus.Record{App: "eusocia", State: "working"}, RunID: st.RunID, Status: st.Status, Revision: st.UpdatedAt, Completed: len(st.Completed)}
	switch st.Status {
	case journal.StatusOK:
		s.State = "done"
	case journal.StatusDomainFailed, journal.StatusInfraError:
		s.State = "error"
	case journal.StatusCanceled:
		s.State = "idle"
	case journal.StatusRunning, journal.StatusWaiting:
		s.InFlight = len(st.Started)
		manual := st.PauseRequested
		for _, w := range st.CurrentWaits() {
			if _, started := st.Started[w.Ref().Key()]; started {
				s.InFlight--
			}
			if _, done := st.Completed[w.Ref().Key()]; done {
				continue
			}
			switch {
			case w.Kind == "approve":
				if _, decided := st.Decision(w.Ref()); decided {
					continue
				}
				s.Approvals++
			case w.Signal != "":
				if _, ok := st.NextSignal(w.Ref(), w.Signal); ok {
					continue
				}
			case w.WakeAt != "":
				if at, err := time.Parse(time.RFC3339Nano, w.WakeAt); err == nil && !now.Before(at) {
					continue
				}
			case w.Kind == "pause" || w.Kind == "manual_pause":
				manual = true
			}
			s.Waiting++
		}
		switch {
		case s.Approvals > 0:
			s.State, s.Kind, s.Message = "blocked", "permission", fmt.Sprintf("Pending approvals: %d", s.Approvals)
		case manual:
			s.State, s.Message = "blocked", "Run paused"
		case active:
			s.Message = "Running"
		case st.ActivePID > 0:
			s.State, s.Message = "blocked", "Worker stopped. Check recovery."
		case st.Status == journal.StatusWaiting:
			s.Message = "Waiting for an event"
			if _, _, ok := st.Recoverable(now, active); ok {
				s.State, s.Message = "blocked", "Ready to resume"
			}
		}
	}
	if s.Message == "" {
		s.Message = s.State
	}
	s.Message += fmt.Sprintf(" · %d completed · %d in flight · %d waiting", s.Completed, s.InFlight, s.Waiting)
	return s
}

func watchStatus(ctx context.Context, store *journal.Store, id, format string, follow bool, stdout, stderr io.Writer) error {
	log, _, err := store.OpenRun(id)
	if err != nil {
		return err
	}
	osc := automaticTerminal(stderr)
	if format == "osc" {
		osc = stdout
	}
	ticks := time.NewTicker(250 * time.Millisecond)
	defer ticks.Stop()
	var previous liveStatus
	for {
		var s liveStatus
		if err := log.Observe(func(st *journal.RunState) { s = summarizeRun(st, store.RunActive(*st, nil), time.Now()) }); err != nil {
			return err
		}
		if s != previous {
			switch format {
			case "json":
				err = json.NewEncoder(stdout).Encode(s)
			case "text":
				_, err = fmt.Fprintf(stdout, "%s  %s  %s\n", s.RunID, s.Status, s.Message)
			}
			if err != nil {
				return err
			}
			if osc != nil {
				if err := s.Record.WriteOSC(osc); err != nil && format == "osc" {
					return err
				}
			}
			previous = s
		}
		if !follow || (s.Status != journal.StatusRunning && s.Status != journal.StatusWaiting) {
			return nil
		}
		select {
		case <-ctx.Done():
			if osc != nil {
				_ = (programstatus.Record{App: "eusocia", State: "idle"}).WriteOSC(osc)
			}
			return nil
		case <-ticks.C:
		}
	}
}
