package tools

import (
	"context"
	"errors"
	"sort"
	"sync"
	"time"
)

var (
	ErrApprovalNotFound = errors.New("approval is no longer pending")
)

type ApprovalRequest struct {
	CallID    string    `json:"call_id"`
	Tool      ToolID    `json:"tool"`
	Caller    Caller    `json:"caller"`
	Args      string    `json:"args"`
	Rule      string    `json:"rule"`
	ExpiresAt time.Time `json:"expires_at"`
}

type pendingApproval struct {
	request  ApprovalRequest
	ctx      context.Context
	done     chan struct{}
	decision Outcome
}

type approvals struct {
	mu      sync.Mutex
	ttl     time.Duration
	pending map[string]*pendingApproval
	watch   map[chan struct{}]struct{}
}

// WithApprovals builds a dispatcher that waits for approval instead of reporting only the policy decision.
func (d *Dispatcher) WithApprovals(ttl time.Duration) *Dispatcher {
	out := *d
	out.approvals = &approvals{
		ttl: ttl, pending: make(map[string]*pendingApproval), watch: make(map[chan struct{}]struct{}),
	}
	return &out
}

func (d *Dispatcher) ApprovalsEnabled() bool {
	return d != nil && d.approvals != nil
}

func (d *Dispatcher) ListApprovals() []ApprovalRequest {
	results := []ApprovalRequest{}
	if d.approvals == nil {
		return results
	}
	b := d.approvals
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	for _, entry := range b.pending {
		if entry.ctx.Err() == nil && now.Before(entry.request.ExpiresAt) {
			results = append(results, entry.request)
		}
	}
	sort.Slice(results, func(i, j int) bool {
		a, b := results[i], results[j]
		if a.ExpiresAt.Equal(b.ExpiresAt) {
			return a.CallID < b.CallID
		}
		return a.ExpiresAt.Before(b.ExpiresAt)
	})
	return results
}

// SubscribeApprovals coalesces changes. After receiving a signal, read a fresh snapshot.
func (d *Dispatcher) SubscribeApprovals() (<-chan struct{}, func()) {
	if d.approvals == nil {
		return nil, func() {}
	}
	b := d.approvals
	notify := make(chan struct{}, 1)
	b.mu.Lock()
	b.watch[notify] = struct{}{}
	b.mu.Unlock()
	return notify, func() {
		b.mu.Lock()
		delete(b.watch, notify)
		b.mu.Unlock()
	}
}

func (d *Dispatcher) ResolveApproval(id string, allow bool) error {
	if d.approvals == nil {
		return ErrApprovalNotFound
	}
	b := d.approvals
	b.mu.Lock()
	defer b.mu.Unlock()
	entry := b.pending[id]
	if entry == nil || entry.ctx.Err() != nil || !time.Now().Before(entry.request.ExpiresAt) {
		return ErrApprovalNotFound
	}
	if allow {
		return d.resolveLocked(entry, ApprovalGranted, "")
	}
	return d.resolveLocked(entry, Denied, "approval_denied")
}

// resolveLocked persists the user's decision before acknowledging or waking the caller.
func (d *Dispatcher) resolveLocked(entry *pendingApproval, status Status, code string) error {
	req := entry.request
	out := Outcome{CallID: req.CallID, Status: status, Code: code, Rule: req.Rule}
	if err := d.record(req.Caller, req.Tool, out); err != nil {
		return err
	}
	entry.decision = out
	delete(d.approvals.pending, req.CallID)
	close(entry.done)
	d.approvals.notifyLocked()
	return nil
}

func (b *approvals) notifyLocked() {
	for ch := range b.watch {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

type approvalWaitKey struct{}

func (d *Dispatcher) waitApproval(ctx context.Context, request ApprovalRequest) (Outcome, error) {
	b := d.approvals
	request.ExpiresAt = time.Now().Add(b.ttl)
	entry := &pendingApproval{request: request, ctx: ctx, done: make(chan struct{})}
	b.mu.Lock()
	b.pending[request.CallID] = entry
	b.notifyLocked()
	b.mu.Unlock()
	remove := func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.pending[request.CallID] == entry {
			delete(b.pending, request.CallID)
			b.notifyLocked()
		}
	}
	defer remove()
	wait := func(ctx context.Context) error {
		defer remove()
		timer := time.NewTimer(time.Until(request.ExpiresAt))
		defer timer.Stop()
		select {
		case <-entry.done:
			return nil
		case <-timer.C:
			b.mu.Lock()
			defer b.mu.Unlock()
			if entry.decision.Status != "" {
				return nil
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			return d.resolveLocked(entry, Denied, "approval_expired")
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	var err error
	if suspend, ok := ctx.Value(approvalWaitKey{}).(func(context.Context, func(context.Context) error) error); ok {
		err = suspend(ctx, wait)
	} else {
		err = wait(ctx)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return entry.decision, err
}
