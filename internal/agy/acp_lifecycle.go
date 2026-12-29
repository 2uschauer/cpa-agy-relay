package agy

import (
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/longafterx/cpa-agy-relay/internal/process"
)

// Serialize CPA lifecycle transitions separately from work admission. The drain
// worker never needs this lock, so recovery can wait for it without blocking turns.
var lifecycle struct {
	sync.Mutex
	cancelDrain func()
	stopped     bool
}

var acpQuiesceState = struct {
	sync.Mutex
	draining bool
	inFlight int64
	idle     chan struct{}
}{}

func beginACPWork() error {
	acpQuiesceState.Lock()
	defer acpQuiesceState.Unlock()
	if acpQuiesceState.draining {
		return newRetryableError("plugin_quiescing", "cpa-agy-relay plugin is shutting down", http.StatusServiceUnavailable)
	}
	acpQuiesceState.inFlight++
	return nil
}

func endACPWork() {
	acpQuiesceState.Lock()
	if acpQuiesceState.inFlight > 0 {
		acpQuiesceState.inFlight--
		if acpQuiesceState.inFlight == 0 && acpQuiesceState.idle != nil {
			close(acpQuiesceState.idle)
			acpQuiesceState.idle = nil
		}
	}
	acpQuiesceState.Unlock()
}

// ConfigurePlugin also handles CPA reconfiguring the old instance after a failed
// replacement. Stop its pending retirement before reopening the process pool.
func ConfigurePlugin(cfg Config, configYAML []byte, accountsDir string) error {
	lifecycle.Lock()
	defer lifecycle.Unlock()
	if lifecycle.stopped {
		return NewError("plugin_stopped", "AgyRelay has shut down", http.StatusServiceUnavailable)
	}
	recovering := lifecycle.cancelDrain != nil
	cancelDrainLocked()
	SetConfig(cfg)
	ConfigureAccountDirs(configYAML, accountsDir)
	if recovering {
		resumeACP()
		log.Printf("%s: resumed after plugin.quiesce", PluginID)
	}
	return nil
}

func resumeACP() {
	acpPool.Lock()
	acpPool.retired = false
	acpPool.Unlock()
	acpQuiesceState.Lock()
	acpQuiesceState.draining = false
	acpQuiesceState.idle = nil
	acpQuiesceState.Unlock()
}

func cancelDrainLocked() {
	if lifecycle.cancelDrain != nil {
		lifecycle.cancelDrain()
		lifecycle.cancelDrain = nil
	}
}

// Drain stops admission immediately. An old instance may be reconfigured even
// after all its residents have exited, until the host calls native shutdown.
func Drain(limit time.Duration) {
	lifecycle.Lock()
	defer lifecycle.Unlock()
	if lifecycle.stopped || lifecycle.cancelDrain != nil {
		return
	}
	idle := make(chan struct{})
	acpQuiesceState.Lock()
	acpQuiesceState.draining = true
	if acpQuiesceState.inFlight == 0 {
		close(idle)
	} else {
		acpQuiesceState.idle = idle
	}
	acpQuiesceState.Unlock()
	installDone := runtimeOps.cancelPending()

	cancel, done := make(chan struct{}), make(chan struct{})
	lifecycle.cancelDrain = func() {
		close(cancel)
		<-done
	}
	safeGo("drainACP", func() {
		defer close(done)
		if installDone != nil {
			// A canceled install may still be cleaning up. Do not block the host RPC.
			<-installDone
		}
		timer := time.NewTimer(limit)
		defer timer.Stop()
		select {
		case <-cancel:
			return
		case <-idle:
		case <-timer.C:
		}
		retireAllACP()
	})
}

func retireAllACP() {
	acpPool.Lock()
	acpPool.retired = true
	acpPool.Unlock()
	closeAllACP()
}

// Retire is the legacy plugin.shutdown RPC. Both ABIs also have a native stop.
func Retire() { Shutdown() }

// Shutdown is final, including when quiesce or the legacy RPC ran first.
func Shutdown() {
	lifecycle.Lock()
	defer lifecycle.Unlock()
	if lifecycle.stopped {
		return
	}
	lifecycle.stopped = true
	acpQuiesceState.Lock()
	acpQuiesceState.draining = true
	acpQuiesceState.Unlock()
	cancelDrainLocked()
	runtimeOps.stop()
	invalidateLimits()
	process.Children.KillAll()
	retireAllACP()
}
