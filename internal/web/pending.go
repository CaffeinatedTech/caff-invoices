package web

// Pending TOTP enrolments, held in memory between "show me the secret" and "here
// is my first code" (F1.10).
//
// Why memory and not a column: a pending secret is a credential, and the account
// row's TOTP columns are guarded by a CHECK that means "fully enrolled". Adding a
// third state to that row would weaken a constraint that currently makes a
// half-enrolled account impossible. The cost of memory is that a restart
// mid-enrolment loses the secret and the owner starts again — which is the correct
// outcome anyway, because an unconfirmed secret should not survive anything.
//
// The ceiling: one process (this app is one process by design), and the map is
// swept by age on access. Upgrade path if that ever changed: a `pending_totp`
// table with a created_at and the same 15-minute expiry.

import (
	"sync"
	"time"
)

// pendingTTL is how long a half-finished enrolment stays usable. Enrolling is a
// one-minute activity; anything older is an abandoned secret and should not be
// confirmable by whoever finds the tab still open.
const pendingTTL = 15 * time.Minute

type pendingStore struct {
	mu sync.Mutex
	m  map[int64]pendingEnrollment
}

// Store records a pending enrolment for a session, replacing any earlier one (a
// second click on "Enable" must not leave two secrets alive).
func (p *pendingStore) Store(sessionID int64, e pendingEnrollment) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.m == nil {
		p.m = make(map[int64]pendingEnrollment)
	}
	// Sweep on write: the map is tiny, and this is the only moment the lock is
	// already held.
	for id, existing := range p.m {
		if time.Since(existing.Created) > pendingTTL {
			delete(p.m, id)
		}
	}
	p.m[sessionID] = e
}

// Load returns the pending enrolment for a session, if it is still fresh.
func (p *pendingStore) Load(sessionID int64) (pendingEnrollment, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.m[sessionID]
	if !ok {
		return pendingEnrollment{}, false
	}
	if time.Since(e.Created) > pendingTTL {
		delete(p.m, sessionID)
		return pendingEnrollment{}, false
	}
	return e, true
}

// Delete forgets a session's pending enrolment.
func (p *pendingStore) Delete(sessionID int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.m, sessionID)
}
