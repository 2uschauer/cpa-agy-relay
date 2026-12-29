package agy

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestDrainRecovery(t *testing.T) {
	for _, tc := range []struct {
		name     string
		inFlight bool
		timeout  bool
	}{
		{"cancel while a turn is busy", true, false},
		{"restart after idle retirement", false, false},
		{"restart after the drain deadline", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, _, _, _ := setupFakeACP(t)
			client, err := acquireACP(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			releaseACP(client)
			if tc.inFlight {
				if err := beginACPWork(); err != nil {
					t.Fatal(err)
				}
			}
			limit := time.Minute
			if tc.timeout {
				limit = 0
			}
			Drain(limit)
			Drain(0) // A second quiesce must not shorten an existing drain.
			if err := beginACPWork(); err == nil || AsError(err).Code != "plugin_quiescing" {
				t.Fatalf("work accepted while draining: %v", err)
			}
			if !tc.inFlight || tc.timeout {
				select {
				case <-client.exited:
				case <-time.After(5 * time.Second):
					t.Fatal("resident did not exit")
				}
			}
			if err := ConfigurePlugin(cfg, nil, ""); err != nil {
				t.Fatal(err)
			}
			if tc.inFlight && !tc.timeout && !client.alive() {
				t.Fatal("recovery killed a busy resident")
			}
			if tc.inFlight {
				acpQuiesceState.Lock()
				n := acpQuiesceState.inFlight
				acpQuiesceState.Unlock()
				if n != 1 {
					t.Fatalf("recovery lost in-flight work: %d", n)
				}
				endACPWork()
			}
			if err := beginACPWork(); err != nil {
				t.Fatalf("work after recovery: %v", err)
			}
			defer endACPWork()
			current, err := acquireACP(context.Background(), CurrentConfig())
			if err != nil {
				t.Fatalf("resident after recovery: %v", err)
			}
			defer releaseACP(current)
			if !current.alive() {
				t.Fatal("recovered resident is not running")
			}
		})
	}
}

func TestShutdownWinsOverRecovery(t *testing.T) {
	cfg, _, _, _ := setupFakeACP(t)
	if err := beginACPWork(); err != nil {
		t.Fatal(err)
	}
	defer endACPWork()
	Drain(time.Hour)
	var wg sync.WaitGroup
	wg.Go(func() { _ = ConfigurePlugin(cfg, nil, "") })
	wg.Go(Shutdown)
	wg.Go(Retire)
	wg.Wait()
	if err := ConfigurePlugin(cfg, nil, ""); err == nil {
		t.Fatal("closed runtime resumed")
	}
	if err := beginACPWork(); err == nil {
		t.Fatal("closed runtime accepted work")
	}
}

func resetACPQuiesceForTest() {
	lifecycle.Lock()
	defer lifecycle.Unlock()
	cancelDrainLocked()
	lifecycle.stopped = false
	acpQuiesceState.Lock()
	acpQuiesceState.inFlight = 0
	acpQuiesceState.Unlock()
	resumeACP()
}

func TestDrainDoesNotWaitForInstallerCleanup(t *testing.T) {
	cfg, _, _, _ := setupFakeACP(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	runtimeOps.Lock()
	runtimeOps.done, runtimeOps.cancel = done, cancel
	runtimeOps.Unlock()
	finish := sync.OnceFunc(func() {
		runtimeOps.Lock()
		close(done)
		runtimeOps.done, runtimeOps.cancel = nil, nil
		runtimeOps.Unlock()
	})
	defer finish()
	returned := make(chan struct{})
	go func() {
		Drain(time.Minute)
		close(returned)
	}()
	select {
	case <-returned:
		if ctx.Err() == nil {
			t.Fatal("quiesce left the CLI operation active")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("quiesce RPC blocked on installer cleanup")
	}
	finish()
	if err := ConfigurePlugin(cfg, nil, ""); err != nil {
		t.Fatal(err)
	}
}
