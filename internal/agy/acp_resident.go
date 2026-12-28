package agy

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Each entry reserves a process slot from before exec until after Wait. A use
// spans one ordinary call, model discovery, or the entire native tool chain.
// The pool mutex protects mutable fields. Closing started publishes the
// immutable handshake result (client and startErr) to all cold-start waiters.
type acpResident struct {
	key, account string
	started      chan struct{}
	cancelStart  context.CancelFunc
	startErr     error
	client       *acpClient
	uses         int
	opened       int
	retiring     bool
	idleSince    time.Time
	timer        *time.Timer
}

var acpPool = struct {
	sync.Mutex
	entries      map[string]*acpResident
	changed      chan struct{}
	generation   uint64
	retired      bool
	limit        int
	recycleAfter int
	idleTimeout  time.Duration
	reconciled   uint64
	enabled      map[string]bool
}{
	entries: make(map[string]*acpResident), changed: make(chan struct{}),
	limit: defaultACPMaxProcesses, recycleAfter: defaultACPRecycleAfterSessions,
	idleTimeout: acpDuration("", defaultACPIdleTimeout),
}

func notifyACPLocked() {
	close(acpPool.changed)
	acpPool.changed = make(chan struct{})
}

func acpPoolKey(cfg Config, account string) string {
	return strings.Join(append([]string{ResolveBinaryPath(cfg.BinaryPath), account, cfg.Workdir, cfg.ACPToolTransport}, acpArgs(cfg)...), "\x00")
}

func acpLimit(cfg Config) int {
	if cfg.ACPMaxProcesses > 0 {
		return cfg.ACPMaxProcesses
	}
	return defaultACPMaxProcesses
}

func acpDuration(raw, fallback string) time.Duration {
	if d, err := time.ParseDuration(raw); err == nil && d > 0 {
		return d
	}
	d, _ := time.ParseDuration(fallback)
	return d
}

// Some agents retain per-session resources after session/close. Stop
// admitting new sessions at the threshold, but let an existing chain
// transfer its lease on replay and finish before the process is reaped.
func (e *acpResident) recycleLocked() bool {
	return e != nil && acpPool.recycleAfter > 0 && e.opened >= acpPool.recycleAfter
}

func (e *acpResident) sessionOpened() {
	if e == nil {
		return
	}
	acpPool.Lock()
	if acpPool.entries[e.key] == e {
		e.opened++
	}
	acpPool.Unlock()
}

func (e *acpResident) useLocked() bool {
	if acpPool.retired || e == nil || e.retiring || e.client == nil || !e.client.alive() {
		return false
	}
	if e.timer != nil {
		e.timer.Stop()
		e.timer = nil
	}
	e.uses++
	return true
}

// A cached transcript is only a hint. Its resident can expire during preflight.
func borrowACP(c *acpClient) bool {
	acpPool.Lock()
	defer acpPool.Unlock()
	e := acpPool.entries[c.key]
	return e != nil && e.client == c && e.useLocked()
}

func livePooledACP(cfg Config) *acpClient {
	key := acpPoolKey(cfg, SessionHome(cfg.AccountHome))
	acpPool.Lock()
	defer acpPool.Unlock()
	if e := acpPool.entries[key]; !acpPool.retired && e != nil && !e.retiring && e.client != nil && e.client.alive() {
		return e.client
	}
	return nil
}

func (e *acpResident) retireLocked(force bool) *acpClient {
	e.retiring = true
	if e.timer != nil {
		e.timer.Stop()
		e.timer = nil
	}
	if e.cancelStart != nil {
		e.cancelStart()
	}
	if force || e.uses == 0 {
		return e.client
	}
	return nil
}

func (e *acpResident) scheduleLocked() {
	if e.timer != nil {
		e.timer.Stop()
	}
	since := e.idleSince
	e.timer = time.AfterFunc(acpPool.idleTimeout-time.Since(since), func() {
		acpPool.Lock()
		var stop *acpClient
		if acpPool.entries[e.key] == e && !e.retiring && e.uses == 0 && e.idleSince == since && time.Since(since) >= acpPool.idleTimeout {
			stop = e.retireLocked(false)
		}
		acpPool.Unlock()
		if stop != nil {
			stop.shutdown(errors.New("agy acp idle timeout"))
		}
	})
}

// Count starting and running residents. Retiring ones still reserve their OS
// process slot, so one eviction never triggers a cascade of extra evictions.
func acpVictimLocked(keep int) *acpClient {
	n := 0
	var oldest *acpResident
	for _, e := range acpPool.entries {
		if e.retiring {
			continue
		}
		n++
		if e.client != nil && e.uses == 0 && (oldest == nil || e.idleSince.Before(oldest.idleSince)) {
			oldest = e
		}
	}
	if n > keep && oldest != nil {
		return oldest.retireLocked(false)
	}
	return nil
}

func acpReapingLocked(target *acpResident) bool {
	if target != nil {
		return target.retiring && target.uses == 0
	}
	for _, e := range acpPool.entries {
		if e.retiring && e.uses == 0 {
			return true
		}
	}
	return false
}

func resizeACP(cfg Config) []*acpClient {
	limit := acpLimit(cfg)
	ttl := acpDuration(cfg.ACPIdleTimeout, defaultACPIdleTimeout)
	acpPool.Lock()
	acpPool.limit, acpPool.idleTimeout, acpPool.recycleAfter = limit, ttl, cfg.ACPRecycleAfterSessions
	var stop []*acpClient
	for _, e := range acpPool.entries {
		if !e.retiring && e.client != nil && e.uses == 0 {
			if e.recycleLocked() {
				stop = append(stop, e.retireLocked(false))
			} else {
				e.scheduleLocked()
			}
		}
	}
	for {
		c := acpVictimLocked(limit)
		if c == nil {
			break
		}
		stop = append(stop, c)
	}
	notifyACPLocked()
	acpPool.Unlock()
	return stop
}

var errACPBusy = NewError(CodeRequestScoped, "acp_busy: all ACP processes are in use. Retry shortly.", http.StatusServiceUnavailable)

func acpInvalidated() error {
	return newRetryableError("agy_acp_invalidated", "ACP process was retired or reconfigured", http.StatusServiceUnavailable)
}

type acpAdmission uint8

const (
	waitForACPSlot acpAdmission = iota
	skipBusyACP
)

func acquireACP(ctx context.Context, cfg Config) (*acpClient, error) {
	return acquireResident(ctx, cfg, waitForACPSlot)
}

// Never evict between looking up a process and leasing it. Reserve a use
// even during startup. The first caller can leave without cancelling the
// other callers' initialization. Waiting for another HOME has a separate
// deadline from joining the same HOME's in-progress handshake.
func acquireResident(ctx context.Context, cfg Config, admission acpAdmission) (*acpClient, error) {
	account := SessionHome(cfg.AccountHome)
	key := acpPoolKey(cfg, account)
	var wait <-chan time.Time
	acpPool.Lock()
	generation, reconciled := acpPool.generation, acpPool.reconciled
	for {
		if err := cfg.ValidateProxy(); err != nil {
			acpPool.Unlock()
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			acpPool.Unlock()
			// The caller can have a shorter deadline than the slot wait.
			// A local capacity timeout must never trigger an agy models fallback.
			if wait != nil && err == context.DeadlineExceeded {
				return nil, errACPBusy
			}
			return nil, classifyAgyError(err, "")
		}
		if acpPool.retired || generation != acpPool.generation || (reconciled != acpPool.reconciled && !acpPool.enabled[account]) {
			acpPool.Unlock()
			return nil, acpInvalidated()
		}
		e := acpPool.entries[key]
		// A hot reduction can leave several busy residents above the cap.
		// Do not feed them new sessions indefinitely. Continuations use
		// their existing leases and can still finish or transfer a call.
		shrinking := len(acpPool.entries) > acpPool.limit
		if !shrinking && !e.recycleLocked() && e.useLocked() {
			acpPool.Unlock()
			return e.client, nil
		}
		if e == nil && len(acpPool.entries) < acpPool.limit {
			startup, cancel := context.WithCancel(context.Background())
			e = &acpResident{key: key, account: account, started: make(chan struct{}), cancelStart: cancel}
			acpPool.entries[key] = e
			go e.start(startup, cfg)
		}
		if !shrinking && e != nil && e.cancelStart != nil && !e.retiring {
			e.uses++
			acpPool.Unlock()
			return e.awaitStart(ctx)
		}
		changed := acpPool.changed
		var victim *acpClient
		if e == nil {
			victim = acpVictimLocked(acpPool.limit - 1)
		}
		// Model resolution precedes execution for a named model. Do not
		// wait twice for busy slots. Reaping a stopped child is different:
		// its successor can still provide a fresh catalog.
		if admission == skipBusyACP && victim == nil && !acpReapingLocked(e) {
			acpPool.Unlock()
			return nil, errACPBusy
		}
		acpPool.Unlock()
		if wait == nil {
			timer := time.NewTimer(acpDuration(cfg.ACPProcessWaitTimeout, defaultACPProcessWaitTimeout))
			defer timer.Stop()
			wait = timer.C
		}
		if victim != nil {
			victim.shutdown(errors.New("ACP process slot needed by another account"))
		}
		select {
		case <-changed:
		case <-wait:
			return nil, errACPBusy
		case <-ctx.Done():
			// Check cancellation under the same branch as a racing notification.
		}
		acpPool.Lock()
	}
}

func (e *acpResident) start(ctx context.Context, cfg Config) {
	c, err := startACP(ctx, cfg, e)
	acpPool.Lock()
	e.cancelStart()
	e.cancelStart = nil
	if err == nil && (e.retiring || !c.alive() || acpPool.entries[e.key] != e) {
		err = acpInvalidated()
	}
	e.client, e.startErr = c, err
	if err != nil {
		e.retiring = true
		if c == nil && acpPool.entries[e.key] == e {
			delete(acpPool.entries, e.key)
		}
	}
	close(e.started)
	notifyACPLocked()
	acpPool.Unlock()
	if err != nil && c != nil {
		c.shutdown(err)
	}
}

func (e *acpResident) awaitStart(ctx context.Context) (*acpClient, error) {
	select {
	case <-e.started:
		if e.startErr != nil {
			return nil, e.startErr
		}
		if ctx.Err() == nil {
			return e.client, nil
		}
	case <-ctx.Done():
	}
	e.release()
	return nil, classifyAgyError(ctx.Err(), "")
}

func releaseACP(c *acpClient) { c.resident.release() }

func (e *acpResident) release() {
	acpPool.Lock()
	if acpPool.entries[e.key] != e {
		acpPool.Unlock()
		return
	}
	e.uses--
	var stop *acpClient
	if e.uses == 0 {
		if e.retiring || e.client == nil || e.recycleLocked() {
			stop = e.retireLocked(false)
		} else {
			e.idleSince = time.Now()
			e.scheduleLocked()
			if len(acpPool.entries) > acpPool.limit {
				stop = acpVictimLocked(acpPool.limit)
			}
		}
		notifyACPLocked()
	}
	acpPool.Unlock()
	if stop != nil {
		stop.shutdown(errors.New("ACP resident retired"))
	}
}

// readLoop calls this after the process group is reaped. Never free capacity
// early, even if a process failed to initialize or was just evicted.
func (c *acpClient) reaped() {
	if c.hub != nil {
		c.hub.detach(c)
	}
	acpConvs.Lock()
	for key, conv := range acpConvs.m {
		if conv.client == c {
			delete(acpConvs.m, key)
		}
	}
	acpConvs.Unlock()
	acpPool.Lock()
	close(c.exited)
	if e := acpPool.entries[c.key]; e != nil && e == c.resident {
		if e.timer != nil {
			e.timer.Stop()
		}
		delete(acpPool.entries, c.key)
		notifyACPLocked()
	}
	acpPool.Unlock()
}

func retireResident(c *acpClient) {
	acpPool.Lock()
	var stop *acpClient
	if e := acpPool.entries[c.key]; e != nil && e.client == c {
		stop = e.retireLocked(false)
	}
	acpPool.Unlock()
	if stop != nil {
		stop.shutdown(errors.New("unhealthy ACP resident retired"))
	}
}

func retireColdACP(c *acpClient) {
	c.mu.Lock()
	cold := c.models.Fetched.IsZero()
	c.mu.Unlock()
	if cold {
		retireResident(c)
	}
}

func retireACPExcept(keep map[string]bool) {
	accounts := make(map[string]bool, len(keep))
	for home := range keep {
		accounts[SessionHome(home)] = true
	}
	mcpTurns.cancelExcept(keep)
	acpConvs.Lock()
	for ref := range acpConvs.native {
		if !accounts[ref.home] {
			delete(acpConvs.native, ref)
		}
	}
	acpConvs.Unlock()
	acpPool.Lock()
	acpPool.reconciled++
	acpPool.enabled = accounts
	notifyACPLocked()
	var stop []*acpClient
	for _, e := range acpPool.entries {
		if !accounts[e.account] {
			if c := e.retireLocked(false); c != nil {
				stop = append(stop, c)
			}
		}
	}
	acpPool.Unlock()
	closeDetachedACP(stop)
}

func detachACPGeneration() []*acpClient {
	mcpTurns.cancelExcept(nil)
	acpPool.Lock()
	acpPool.generation++
	var stop []*acpClient
	for _, e := range acpPool.entries {
		if c := e.retireLocked(true); c != nil {
			stop = append(stop, c)
		}
	}
	notifyACPLocked()
	acpPool.Unlock()
	dropAllConvs()
	return stop
}

func closeDetachedACP(clients []*acpClient) {
	for _, c := range clients {
		c.shutdown(errors.New("agy acp pool closed"))
	}
}

// Wait for the OS and private-directory cleanup on final shutdown, including
// children still inside initialize. Never hold the pool lock across Wait or
// block the host indefinitely if a child is stuck in the kernel.
func closeAllACP() {
	closeDetachedACP(detachACPGeneration())
	timer := time.NewTimer(acpCloseTimeout)
	defer timer.Stop()
	for {
		acpPool.Lock()
		var changed <-chan struct{}
		for _, e := range acpPool.entries {
			if e.retiring {
				changed = acpPool.changed
				break
			}
		}
		acpPool.Unlock()
		if changed == nil {
			return
		}
		select {
		case <-changed:
		case <-timer.C:
			log.Print("cpa-agy-relay: timed out waiting for ACP processes to exit")
			return
		}
	}
}
