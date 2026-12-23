package workspace

// Disbursement in the background. The API stores the request in the workspace (Run.Queued), so it survives
// restarts without a separate queue, and the worker completes it.

import (
	"context"
	"errors"
	"log/slog"
	"time"
)

// Queue is a store the worker can scan.
type Queue interface {
	Store
	// Revisions is every tenant's current workspace revision.
	Revisions(ctx context.Context) (map[string]int64, error)
}

const workerUser = "payroll-worker"

// QueuePayroll is s with its disbursement waiting for the worker. The caller has checked, with Apply, that
// the disbursement is allowed.
func (s *State) QueuePayroll(actor Actor) *State {
	next := s.Clone()
	next.Run.Queued = &Queued{By: actor.User, At: actor.stamp()}
	next.record("payroll.queue", "", actor)
	return next
}

// processQueued completes the queued disbursement. A failure is reported in the workspace and the cycle
// stays unpaid, to be disbursed again.
func (s *State) processQueued(now time.Time) *State {
	actor := Actor{User: s.Run.Queued.By, Now: now}
	ready := s.Clone()
	ready.Run.Queued = nil
	next, err := Apply(ready, "payroll.advance", []byte(`{"confirm":true}`), actor)
	if err != nil {
		slog.Warn("payroll processing failed", "error", err)
		ready.Notifications = append([]Notification{{ID: "N-" + actor.millis(), Text: "Payroll processing failed: " + err.Error()}}, ready.Notifications...)
		return ready
	}
	return next
}

// Deliver stores an event in its organization's workspace and applies it.
func Deliver(ctx context.Context, q Queue, ev Event) error {
	if ev.TenantID == "" || len(ev.TenantID) > 80 {
		return Refused("event without an organization")
	}
	for {
		s, revision, err := q.Load(ctx, ev.TenantID, workerUser)
		if err != nil {
			return err
		}
		next, err := s.Receive(ev, time.Now())
		if errors.Is(err, ErrInboxFull) {
			return err
		}
		if err != nil {
			return Refused(err.Error())
		}
		if next == nil {
			return nil
		}
		if _, err = q.Save(ctx, ev.TenantID, workerUser, revision, next); !errors.Is(err, ErrConflict) {
			return err
		}
	}
}

// Refused is an event that will never be accepted.
type Refused string

func (r Refused) Error() string { return string(r) }

// ProcessQueued runs every queued disbursement and retries waiting events. seen remembers revisions with nothing to do, so that an
// unchanged workspace is not decrypted again.
func ProcessQueued(ctx context.Context, q Queue, seen map[string]int64) error {
	revisions, err := q.Revisions(ctx)
	if err != nil {
		return err
	}
	var failures []error
	for tenant, revision := range revisions {
		if seen[tenant] == revision {
			continue
		}
		s, revision, err := q.Load(ctx, tenant, workerUser)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		next, changed := s, false
		if s.Run.Queued != nil {
			next, changed = s.processQueued(time.Now()), true
		}
		// Events that were waiting may apply now.
		if applied, ok := next.ApplyInbox(time.Now()); ok {
			next, changed = applied, true
		}
		if !changed {
			seen[tenant] = revision
			continue
		}
		// On a conflict the next pass reads the newer workspace.
		if _, err := q.Save(ctx, tenant, workerUser, revision, next); err != nil && !errors.Is(err, ErrConflict) {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// Revisions implements Queue.
func (st *SQLStore) Revisions(ctx context.Context) (map[string]int64, error) {
	rows, err := st.DB.QueryContext(ctx, "SELECT tenant_id, revision FROM pay_workspace")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var tenant string
		var revision int64
		if err := rows.Scan(&tenant, &revision); err != nil {
			return nil, err
		}
		out[tenant] = revision
	}
	return out, rows.Err()
}
