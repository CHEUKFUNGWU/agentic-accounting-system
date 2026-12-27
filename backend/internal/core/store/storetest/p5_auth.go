package storetest

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"testing"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
)

// ---------------------------------------------------------------------------
// P5 — auth (core/auth.py, api_auth.py, auth_cli.py)
//
// The assertions are behavioural — every one is reachable through the Store
// interface on both adapters — and the concurrent ones pin properties that
// hold under any interleaving, never a timing.
// ---------------------------------------------------------------------------

// p5Now is the suite's P5 clock (unix seconds) for the auth tables.
const p5Now int64 = 1760000000

// p5Hash values stand in for argon2 PHC strings: opaque text to the store,
// never a real credential.
const (
	p5HashV1 = "not-a-real-hash-v1"
	p5HashV2 = "not-a-real-hash-v2"
)

func p5Buckets(peer, user string) [2]string {
	return [2]string{store.TokenDigest("ip:" + peer), store.TokenDigest("user:" + user)}
}

// testP5LoginThrottle pins api_auth.login's budget reservation and lock
// escalation, statement for statement: two buckets, a budget of 20 failures
// per 15-minute window, a lock that starts at five failures and escalates
// 30 * 2**min(failures-5, 5) capped at 900, a refused reservation that
// consumes nothing, the success path's give-back and reset, and one shared
// budget under concurrent first attempts.
func testP5LoginThrottle(t *testing.T, newStore func(t *testing.T) store.Store) {
	ctx := context.Background()
	st, _ := open(t, newStore)
	now := p5Now

	throttled := func(err error) bool {
		return errors.Is(err, store.ErrLoginThrottled) && store.KindOf(err) == store.KindLoginThrottled
	}

	// 1. Five failures lock the account's bucket for 30 s — and the peer's
	// with it: the failure path sets the lock on BOTH buckets.
	peer := store.TokenDigest("ip:203.0.113.9")
	user1 := store.TokenDigest("user:one")
	locked := [2]string{peer, user1}
	for i := 1; i <= 5; i++ {
		if err := st.ReserveLoginBudget(ctx, locked, now); err != nil {
			t.Fatalf("reservation %d: %v", i, err)
		}
		if err := st.RecordLoginFailure(ctx, locked, "one", now); err != nil {
			t.Fatalf("failure record %d: %v", i, err)
		}
	}
	if err := st.ReserveLoginBudget(ctx, locked, now); !throttled(err) {
		t.Fatalf("reservation after five failures: %v (kind %q), want ErrLoginThrottled", err, store.KindOf(err))
	}
	// The peer is locked with the account: another account from it is
	// refused too — and the account is refused from another peer.
	if err := st.ReserveLoginBudget(ctx, p5Buckets("203.0.113.9", "two"), now); !throttled(err) {
		t.Fatalf("another account from the locked peer: %v, want LOGIN_THROTTLED", err)
	}
	if err := st.ReserveLoginBudget(ctx, p5Buckets("198.51.100.200", "one"), now); !throttled(err) {
		t.Fatalf("the locked account from another peer: %v, want LOGIN_THROTTLED", err)
	}
	// The locks lapse on schedule: the first peer is admitted again at
	// now+30, not one second earlier.
	if err := st.ReserveLoginBudget(ctx, locked, now+29); !throttled(err) {
		t.Fatalf("one second before the lock lapses: %v, want LOGIN_THROTTLED", err)
	}
	if err := st.ReserveLoginBudget(ctx, locked, now+30); err != nil {
		t.Fatalf("when the lock lapses: %v", err)
	}

	// The budget: twenty failures per peer per fifteen-minute window, and a
	// refused reservation consumes nothing. On the second peer the refusal
	// above took its peer increment and rolled it back with it, so the peer
	// still holds a FULL budget: twenty other accounts are admitted at the
	// same instant and the twenty-first is refused, whichever account it
	// names. (A leaked increment would stop the twentieth.)
	for i := 0; i < 20; i++ {
		if err := st.ReserveLoginBudget(ctx, p5Buckets("198.51.100.200", fmt.Sprintf("fresh-%d", i)), now); err != nil {
			t.Fatalf("account %d after a refused reservation: %v — the refusal must roll back its peer increment", i, err)
		}
	}
	if err := st.ReserveLoginBudget(ctx, p5Buckets("198.51.100.200", "over"), now); !throttled(err) {
		t.Fatalf("21st attempt: %v, want LOGIN_THROTTLED", err)
	}
	// The window: fifteen minutes after it opened (window_start <= now-900)
	// the budget starts over.
	if err := st.ReserveLoginBudget(ctx, p5Buckets("198.51.100.200", "over"), now+900); err != nil {
		t.Fatalf("first attempt after the window: %v", err)
	}

	// 2. The lock escalates while the failures keep coming: 30, 60, 120 and
	// 240 seconds, each measured from the attempt that earned it (the i-th
	// failure, i >= 5, locks for 30 * 2**(i-5)).
	escPeer := store.TokenDigest("ip:198.51.100.1")
	esc := [2]string{escPeer, store.TokenDigest("user:escalating")}
	at := now
	for i := 1; i <= 5; i++ {
		if err := st.ReserveLoginBudget(ctx, esc, at); err != nil {
			t.Fatalf("escalation reservation %d: %v", i, err)
		}
		if err := st.RecordLoginFailure(ctx, esc, "escalating", at); err != nil {
			t.Fatalf("escalation failure %d: %v", i, err)
		}
	}
	for i, step := range []int64{30, 60, 120, 240} {
		failure := i + 5
		if err := st.ReserveLoginBudget(ctx, esc, at+step-1); !throttled(err) {
			t.Fatalf("one second before the %d-second lock lapses (failure %d): %v, want LOGIN_THROTTLED", step, failure, err)
		}
		if err := st.ReserveLoginBudget(ctx, esc, at+step); err != nil {
			t.Fatalf("when the %d-second lock lapses (failure %d): %v", step, failure, err)
		}
		if err := st.RecordLoginFailure(ctx, esc, "escalating", at+step); err != nil {
			t.Fatalf("escalation failure at + %d: %v", step, err)
		}
		at += step
	}
	// The ninth failure locked for 480 s, until now+930 — and the window
	// opened at now, so it is stale exactly then (window_start <= now-900):
	// the count starts OVER instead of escalating to a 900 s lock. While the
	// lock holds nothing is admitted.
	if err := st.ReserveLoginBudget(ctx, esc, now+929); !throttled(err) {
		t.Fatalf("inside the 480-second lock: %v, want LOGIN_THROTTLED", err)
	}
	if err := st.ReserveLoginBudget(ctx, esc, now+930); err != nil {
		t.Fatalf("when the window has gone stale: %v", err)
	}
	if err := st.RecordLoginFailure(ctx, esc, "escalating", now+930); err != nil {
		t.Fatalf("escalation failure at the stale window: %v", err)
	}
	// Had the count escalated to ten, that record would have locked the
	// bucket for 900 s; because the window reset it to one, the very next
	// second is admitted.
	if err := st.ReserveLoginBudget(ctx, esc, now+931); err != nil {
		t.Fatalf("the stale window must restart the count instead of escalating: %v", err)
	}

	// 3. Concurrent first attempts share ONE budget: of twenty-five
	// simultaneous reservations on fresh buckets exactly twenty succeed —
	// the insert-if-absent and the conditional UPDATE hold together across
	// concurrent transactions on both databases (the reference's
	// "concurrent first attempts do not bypass the throttle").
	race := p5Buckets("192.0.2.1", "racing")
	const attempts = 25
	errs := make([]error, attempts)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < attempts; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			errs[i] = st.ReserveLoginBudget(ctx, race, now)
		}(i)
	}
	close(start)
	wg.Wait()
	ok, refused := 0, 0
	for i, err := range errs {
		switch {
		case err == nil:
			ok++
		case throttled(err):
			refused++
		default:
			t.Fatalf("concurrent reservation %d: %v", i, err)
		}
	}
	if ok != 20 || refused != 5 {
		t.Fatalf("concurrent first attempts: %d reserved, %d refused; want exactly 20/5 (one budget of 20)", ok, refused)
	}

	// The failure path files its event.
	overview, err := st.AdminOverview(ctx, now)
	if err != nil {
		t.Fatalf("overview: %v", err)
	}
	if n := countEvents(overview, "LOGIN_FAIL", "one"); n != 5 {
		t.Fatalf("LOGIN_FAIL events for 'one' = %d, want one per failure (5)", n)
	}
	if n := countEvents(overview, "LOGIN_FAIL", "escalating"); n != 10 {
		t.Fatalf("LOGIN_FAIL events for 'escalating' = %d, want one per recorded failure (5 + 4 + 1)", n)
	}
	// A reservation alone files nothing: only the failure path does.
	if n := countEvents(overview, "LOGIN_FAIL", "fresh-3"); n != 0 {
		t.Fatalf("LOGIN_FAIL events for an account that only reserved = %d, want 0", n)
	}
}

// testP5LoginSuccess pins the success half of login (CompleteLogin): the
// peer budget gets one attempt back and never goes below zero, this
// account's bucket resets to 0/0 (lock included), the session row and its
// LOGIN_OK event are written, a presented session is revoked and a rehash
// is stored — and logout revokes.
func testP5LoginSuccess(t *testing.T, newStore func(t *testing.T) store.Store) {
	ctx := context.Background()
	st, _ := open(t, newStore)
	now := p5Now

	id, err := st.ProvisionPrincipal(ctx, store.ProvisionPrincipalCommand{
		Principal: store.Principal{PrincipalKey: "p5-human", DisplayName: "P5 Human",
			PositionID: "FOUNDER_DIRECTOR", CreatedAt: now},
		PasswordHash: p5HashV1, EventDetail: "Local operator provisioning",
	})
	if err != nil {
		t.Fatalf("provision: %v", err)
	}

	// The LOGIN_OK row's principal_key is the caller's to carry (the
	// reference passes the looked-up row's key); its other fields default.
	loginOK := store.AuthEvent{PrincipalKey: "p5-human"}

	newSession := func(token string, at int64) store.AuthSession {
		return store.AuthSession{
			SessionID:   store.TokenDigest(token),
			PrincipalID: id,
			CSRFHash:    store.TokenDigest("csrf:" + token),
			CreatedAt:   at,
			ExpiresAt:   at + 8*3600,
		}
	}

	// Give-back, never below zero: a peer bucket at one failure is emptied
	// by one login and stays at zero through a second.
	back := p5Buckets("give-back", "a")
	if err := st.ReserveLoginBudget(ctx, back, now); err != nil {
		t.Fatalf("reserve: %v", err)
	}
	first := newSession("session-first", now)
	if _, err := st.CompleteLogin(ctx, store.CompleteLoginCommand{
		PeerBucket: back[0], UserBucket: back[1], Session: first, Event: loginOK}); err != nil {
		t.Fatalf("complete login: %v", err)
	}
	second := newSession("session-second", now)
	if _, err := st.CompleteLogin(ctx, store.CompleteLoginCommand{
		PeerBucket: back[0], UserBucket: back[1], Session: second,
		NewSecretHash: p5HashV2, Event: loginOK}); err != nil {
		t.Fatalf("complete login again: %v", err)
	}
	for i := 0; i < 20; i++ {
		if err := st.ReserveLoginBudget(ctx, p5Buckets("give-back", fmt.Sprintf("fill-%d", i)), now); err != nil {
			t.Fatalf("fill %d: %v", i, err)
		}
	}
	if err := st.ReserveLoginBudget(ctx, p5Buckets("give-back", "over"), now); err == nil || store.KindOf(err) != store.KindLoginThrottled {
		t.Fatalf("attempt past the give-back budget: %v, want LOGIN_THROTTLED (the bucket must not go below zero)", err)
	}

	// A login frees exactly one attempt of an exhausted peer budget, and
	// resets the account's own bucket.
	spent := store.TokenDigest("ip:spent")
	for i := 0; i < 20; i++ {
		if err := st.ReserveLoginBudget(ctx, p5Buckets("spent", fmt.Sprintf("u-%d", i)), now); err != nil {
			t.Fatalf("spend %d: %v", i, err)
		}
	}
	member := p5Buckets("spent", "u-7")
	third := newSession("session-third", now)
	if _, err := st.CompleteLogin(ctx, store.CompleteLoginCommand{
		PeerBucket: spent, UserBucket: member[1], Session: third, Event: loginOK}); err != nil {
		t.Fatalf("complete login on spent budget: %v", err)
	}
	if err := st.ReserveLoginBudget(ctx, member, now); err != nil {
		t.Fatalf("the account's own bucket must be reset and one peer attempt given back: %v", err)
	}
	if err := st.ReserveLoginBudget(ctx, p5Buckets("spent", "u-99"), now); err == nil || store.KindOf(err) != store.KindLoginThrottled {
		t.Fatalf("a second attempt past the freed one: %v, want LOGIN_THROTTLED (exactly one attempt is given back)", err)
	}

	// The reset clears the ACCOUNT's lock: five failures, then a successful
	// login. It is the account's bucket alone that resets — the peer's own
	// lock from those five failures runs its 30 seconds (the success path
	// gives one attempt back and touches no lock).
	lockedUser := p5Buckets("lock-reset", "victim")
	for i := 0; i < 5; i++ {
		if err := st.ReserveLoginBudget(ctx, lockedUser, now); err != nil {
			t.Fatalf("reserve %d: %v", i, err)
		}
		if err := st.RecordLoginFailure(ctx, lockedUser, "victim", now); err != nil {
			t.Fatalf("record %d: %v", i, err)
		}
	}
	if err := st.ReserveLoginBudget(ctx, lockedUser, now+10); err == nil {
		t.Fatal("a locked bucket admitted an attempt")
	}
	fourth := newSession("session-fourth", now+10)
	if _, err := st.CompleteLogin(ctx, store.CompleteLoginCommand{
		PeerBucket: lockedUser[0], UserBucket: lockedUser[1], Session: fourth, Event: loginOK}); err != nil {
		t.Fatalf("complete login on locked bucket: %v", err)
	}
	// The account's bucket is 0/0 now: from another peer it is admitted at
	// once, and again the next second.
	if err := st.ReserveLoginBudget(ctx, p5Buckets("lock-reset-other", "victim"), now+10); err != nil {
		t.Fatalf("after a successful login the account's bucket must be reset to 0/0: %v", err)
	}
	if err := st.ReserveLoginBudget(ctx, p5Buckets("lock-reset-other", "victim"), now+11); err != nil {
		t.Fatalf("the reset account's second attempt: %v", err)
	}
	// The peer's lock is untouched by the login, and lapses on schedule.
	if err := st.ReserveLoginBudget(ctx, lockedUser, now+29); err == nil {
		t.Fatal("a successful login unlocked the peer bucket")
	}
	if err := st.ReserveLoginBudget(ctx, lockedUser, now+30); err != nil {
		t.Fatalf("when the peer's lock lapses: %v", err)
	}

	// The rows the four success-path logins above wrote.
	got, err := st.SessionByDigest(ctx, first.SessionID)
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	if got.SessionID != first.SessionID || got.PrincipalID != id || got.CSRFHash != first.CSRFHash ||
		got.CreatedAt != first.CreatedAt || got.ExpiresAt != first.ExpiresAt || got.RevokedAt != nil {
		t.Fatalf("session row = %+v, want %+v", got, first)
	}
	if hash, err := st.PrincipalSecret(ctx, id); err != nil || hash != p5HashV2 {
		t.Fatalf("rehash: hash = %q err = %v, want %q", hash, err, p5HashV2)
	}
	overview, err := st.AdminOverview(ctx, now)
	if err != nil {
		t.Fatalf("overview: %v", err)
	}
	if n := countEvents(overview, "LOGIN_OK", "p5-human"); n != 4 {
		t.Fatalf("LOGIN_OK events = %d, want one per CompleteLogin (4)", n)
	}
	if _, err := st.SessionByDigest(ctx, store.TokenDigest("no-such-session")); store.KindOf(err) != store.KindSessionNotFound {
		t.Fatalf("unknown session: %v, want SESSION_NOT_FOUND", err)
	}

	// A presented session is revoked by the login that replaces it.
	fifth := newSession("session-fifth", now+20)
	if _, err := st.CompleteLogin(ctx, store.CompleteLoginCommand{
		PeerBucket: back[0], UserBucket: back[1], OldTokenDigest: first.SessionID, Session: fifth, Event: loginOK,
	}); err != nil {
		t.Fatalf("complete login with a presented session: %v", err)
	}
	replaced, err := st.SessionByDigest(ctx, first.SessionID)
	if err != nil || replaced.RevokedAt == nil || *replaced.RevokedAt != now+20 {
		t.Fatalf("presented session after replacement = %+v (err %v), want revoked at %d", replaced, err, now+20)
	}

	// Logout revokes the session; a bearer logout writes its event only.
	if err := st.Logout(ctx, store.LogoutCommand{SessionDigest: fifth.SessionID,
		PrincipalKey: "p5-human", CredentialID: fifth.SessionID, IsSession: true, At: now + 30}); err != nil {
		t.Fatalf("logout: %v", err)
	}
	loggedOut, err := st.SessionByDigest(ctx, fifth.SessionID)
	if err != nil || loggedOut.RevokedAt == nil || *loggedOut.RevokedAt != now+30 {
		t.Fatalf("session after logout = %+v (err %v), want revoked at %d", loggedOut, err, now+30)
	}
	untouched, err := st.SessionByDigest(ctx, third.SessionID)
	if err != nil || untouched.RevokedAt != nil {
		t.Fatalf("a logout revoked another session: %+v (err %v)", untouched, err)
	}
	if err := st.Logout(ctx, store.LogoutCommand{PrincipalKey: "p5-human",
		CredentialID: "cred-bearer", At: now + 31}); err != nil {
		t.Fatalf("bearer logout: %v", err)
	}
	overview, err = st.AdminOverview(ctx, now)
	if err != nil {
		t.Fatalf("overview: %v", err)
	}
	if n := countEvents(overview, "LOGOUT", "p5-human"); n != 2 {
		t.Fatalf("LOGOUT events = %d, want one per logout (2)", n)
	}
}

func countEvents(ov store.AdminOverview, event, principalKey string) int {
	n := 0
	for _, e := range ov.Events {
		if e.Event == event && e.PrincipalKey == principalKey {
			n++
		}
	}
	return n
}

// testP5PrincipalAdmin pins provisioning (provision_principal), the auth_cli
// actions, credentials (issue_key / revoke-key), seeding and the admin
// overview's lists.
func testP5PrincipalAdmin(t *testing.T, newStore func(t *testing.T) store.Store) {
	ctx := context.Background()
	st, hooks := open(t, newStore)
	now := p5Now

	// A seeded agent principal (no password), as seed_principals leaves it.
	seeded := store.Principal{PrincipalID: "p5-seeded-agent", PrincipalKey: "p5-z-agent",
		DisplayName: "Seeded Agent", PositionID: "AP_CLERK", IsHuman: false, Status: "ACTIVE",
		MaxAutoApproveFuncAmount: "0.0000", MinConfidenceThreshold: "0.9500", CreatedAt: now}
	if err := hooks.SeedPrincipal(ctx, seeded); err != nil {
		t.Fatalf("seed principal: %v", err)
	}

	// Provisioning an existing identity with the same position and kind
	// changes no row and returns the EXISTING id — and still files its
	// PRINCIPAL_PROVISIONED event (the reference adds it unconditionally),
	// so the command's clock is required on this path too.
	if _, err := st.ProvisionPrincipal(ctx, store.ProvisionPrincipalCommand{
		Principal:   store.Principal{PrincipalKey: "p5-z-agent", DisplayName: "Renamed", PositionID: "AP_CLERK"},
		EventDetail: "Local operator provisioning",
	}); err == nil {
		t.Fatal("a re-provision without a clock was accepted: its event needs occurred_at")
	}
	id, err := st.ProvisionPrincipal(ctx, store.ProvisionPrincipalCommand{
		Principal:   store.Principal{PrincipalKey: "p5-z-agent", DisplayName: "Renamed", PositionID: "AP_CLERK", CreatedAt: now + 1},
		EventDetail: "Local operator provisioning",
	})
	if err != nil {
		t.Fatalf("re-provision agent: %v", err)
	}
	if id != seeded.PrincipalID {
		t.Fatalf("re-provision returned id %q, want the existing %q", id, seeded.PrincipalID)
	}
	row, err := st.PrincipalByKey(ctx, "p5-z-agent")
	if err != nil || row.DisplayName != "Seeded Agent" {
		t.Fatalf("re-provision rewrote the row: %+v (err %v)", row, err)
	}
	overview, err := st.AdminOverview(ctx, now)
	if err != nil {
		t.Fatalf("overview: %v", err)
	}
	if n := countEvents(overview, "PRINCIPAL_PROVISIONED", "p5-z-agent"); n != 1 {
		t.Fatalf("PRINCIPAL_PROVISIONED events for the re-provisioned agent = %d, want 1", n)
	}
	if _, err := st.PrincipalSecret(ctx, seeded.PrincipalID); store.KindOf(err) != store.KindPrincipalSecretNotFound {
		t.Fatalf("an agent's secret: %v, want PRINCIPAL_SECRET_NOT_FOUND", err)
	}

	// Provisioning cannot silently change a seed's position or kind.
	for name, cmd := range map[string]store.ProvisionPrincipalCommand{
		"position": {Principal: store.Principal{PrincipalKey: "p5-z-agent", PositionID: "AR_CLERK"}},
		"kind":     {Principal: store.Principal{PrincipalKey: "p5-z-agent", PositionID: "AP_CLERK"}, PasswordHash: p5HashV1},
	} {
		_, err := st.ProvisionPrincipal(ctx, cmd)
		if store.KindOf(err) != store.KindProvisionConflict {
			t.Fatalf("provisioning that changes the %s: %v, want PROVISION_CONFLICT", name, err)
		}
	}
	row, err = st.PrincipalByKey(ctx, "p5-z-agent")
	if err != nil || row.PositionID != "AP_CLERK" || row.IsHuman {
		t.Fatalf("a refused provisioning changed the row: %+v (err %v)", row, err)
	}

	// A new human identity: id returned, is_human from the password, the
	// secret stored, the threshold defaults of the model.
	humanID, err := st.ProvisionPrincipal(ctx, store.ProvisionPrincipalCommand{
		Principal: store.Principal{PrincipalKey: "p5-a-human", DisplayName: "Auditor (human)",
			PositionID: "AUDITOR_READONLY", CreatedAt: now},
		PasswordHash: p5HashV1, EventDetail: "Local operator provisioning",
	})
	if err != nil {
		t.Fatalf("provision human: %v", err)
	}
	if humanID == "" || humanID == seeded.PrincipalID {
		t.Fatalf("provision returned id %q", humanID)
	}
	human, err := st.PrincipalByKey(ctx, "p5-a-human")
	if err != nil || !human.IsHuman || human.PositionID != "AUDITOR_READONLY" || human.Status != "ACTIVE" ||
		human.PrincipalID != humanID || human.CreatedAt != now {
		t.Fatalf("human row = %+v (err %v)", human, err)
	}
	if hash, err := st.PrincipalSecret(ctx, humanID); err != nil || hash != p5HashV1 {
		t.Fatalf("secret = %q err = %v, want %q", hash, err, p5HashV1)
	}
	// A second password on an identity that has one is refused.
	_, err = st.ProvisionPrincipal(ctx, store.ProvisionPrincipalCommand{
		Principal:    store.Principal{PrincipalKey: "p5-a-human", PositionID: "AUDITOR_READONLY"},
		PasswordHash: p5HashV2})
	if store.KindOf(err) != store.KindProvisionConflict {
		t.Fatalf("a second password: %v, want PROVISION_CONFLICT", err)
	}
	// ... and a new agent gets a generated id.
	agentID, err := st.ProvisionPrincipal(ctx, store.ProvisionPrincipalCommand{
		Principal: store.Principal{PrincipalKey: "p5-m-agent", DisplayName: "Made Agent",
			PositionID: "CASHIER", CreatedAt: now},
	})
	if err != nil || agentID == "" {
		t.Fatalf("provision agent: id %q err %v", agentID, err)
	}
	if agent, err := st.PrincipalByKey(ctx, "p5-m-agent"); err != nil || agent.IsHuman {
		t.Fatalf("agent row = %+v (err %v), want an agent (is_human false)", agent, err)
	}

	// Lookups.
	if _, err := st.PrincipalByKey(ctx, "nobody"); store.KindOf(err) != store.KindPrincipalNotFound {
		t.Fatalf("unknown principal: %v, want PRINCIPAL_NOT_FOUND", err)
	}

	// reset-password.
	if err := st.ResetPrincipalSecret(ctx, humanID, p5HashV2); err != nil {
		t.Fatalf("reset secret: %v", err)
	}
	if hash, err := st.PrincipalSecret(ctx, humanID); err != nil || hash != p5HashV2 {
		t.Fatalf("secret after reset = %q err = %v, want %q", hash, err, p5HashV2)
	}
	if err := st.ResetPrincipalSecret(ctx, agentID, p5HashV1); store.KindOf(err) != store.KindPrincipalSecretNotFound {
		t.Fatalf("reset on an account without a password: %v, want PRINCIPAL_SECRET_NOT_FOUND", err)
	}
	// An unknown key is the reference's "Unknown principal key.": it looks
	// the principal up before the secret.
	if err := st.ResetPrincipalSecret(ctx, "no-such-principal", p5HashV1); store.KindOf(err) != store.KindPrincipalNotFound {
		t.Fatalf("reset on an unknown principal: %v, want PRINCIPAL_NOT_FOUND", err)
	}

	// suspend / terminate-sessions.
	if err := st.SetPrincipalStatus(ctx, humanID, "SUSPENDED"); err != nil {
		t.Fatalf("suspend: %v", err)
	}
	if row, err := st.PrincipalByKey(ctx, "p5-a-human"); err != nil || row.Status != "SUSPENDED" {
		t.Fatalf("status after suspend = %q err %v", row.Status, err)
	}
	if err := st.SetPrincipalStatus(ctx, "no-such-principal", "SUSPENDED"); store.KindOf(err) != store.KindPrincipalNotFound {
		t.Fatalf("suspend an unknown principal: %v, want PRINCIPAL_NOT_FOUND", err)
	}
	for i, token := range []string{"term-a", "term-b"} {
		session := store.AuthSession{SessionID: store.TokenDigest(token), PrincipalID: humanID,
			CSRFHash: store.TokenDigest("csrf:" + token), CreatedAt: now, ExpiresAt: now + 3600}
		if _, err := st.CompleteLogin(ctx, store.CompleteLoginCommand{
			PeerBucket: store.TokenDigest("ip:term"), UserBucket: store.TokenDigest("user:term"),
			Session: session}); err != nil {
			t.Fatalf("session %d: %v", i, err)
		}
	}
	if err := st.TerminateSessions(ctx, humanID, now+100); err != nil {
		t.Fatalf("terminate sessions: %v", err)
	}
	for _, token := range []string{"term-a", "term-b"} {
		session, err := st.SessionByDigest(ctx, store.TokenDigest(token))
		if err != nil || session.RevokedAt == nil || *session.RevokedAt != now+100 {
			t.Fatalf("session %s after terminate = %+v (err %v), want revoked at %d", token, session, err, now+100)
		}
	}

	// issue-key / revoke-key.
	cred := store.ApiCredential{CredentialID: "p5-cred-1", PrincipalID: agentID,
		TokenPrefix: "aas1.p5cred", TokenHash: store.TokenDigest("aas1.p5-credential-token"),
		IssuedAt: now, ExpiresAt: now + 90*86400}
	if err := st.InsertCredential(ctx, cred, store.AuthEvent{Event: "TOKEN_ISSUED",
		PrincipalKey: "p5-m-agent", CredentialID: cred.CredentialID, OccurredAt: now}); err != nil {
		t.Fatalf("insert credential: %v", err)
	}
	resolved, err := st.ResolveApiCredential(ctx, "aas1.p5-credential-token")
	if err != nil || resolved.CredentialID != cred.CredentialID || resolved.RevokedAt != nil {
		t.Fatalf("issued credential = %+v (err %v)", resolved, err)
	}
	if err := st.RevokeCredential(ctx, cred.CredentialID, store.AuthEvent{Event: "TOKEN_REVOKED",
		PrincipalKey: "local-operator", CredentialID: cred.CredentialID, Detail: "rotated", OccurredAt: now + 50}); err != nil {
		t.Fatalf("revoke credential: %v", err)
	}
	resolved, err = st.ResolveApiCredential(ctx, "aas1.p5-credential-token")
	if err != nil || resolved.RevokedAt == nil || *resolved.RevokedAt != now+50 {
		t.Fatalf("revoked credential = %+v (err %v), want revoked at %d", resolved, err, now+50)
	}
	if err := st.RevokeCredential(ctx, "no-such-credential", store.AuthEvent{Event: "TOKEN_REVOKED",
		PrincipalKey: "local-operator", OccurredAt: now}); store.KindOf(err) != store.KindCredentialNotFound {
		t.Fatalf("revoke an unknown credential: %v, want CREDENTIAL_NOT_FOUND", err)
	}

	// Seeding is insert-if-absent by principal_key and leaves existing rows
	// exactly as they are.
	if err := st.SeedPrincipals(ctx, []store.Principal{
		{PrincipalID: "p5-seed-b", PrincipalKey: "p5-s-bravo", DisplayName: "Bravo", PositionID: "CASHIER",
			Status: "ACTIVE", MaxAutoApproveFuncAmount: "0.0000", MinConfidenceThreshold: "0.9000", CreatedAt: now},
		{PrincipalID: "p5-seed-a", PrincipalKey: "p5-s-alpha", DisplayName: "Alpha", PositionID: "AR_CLERK",
			IsHuman: true, Status: "ACTIVE", MaxAutoApproveFuncAmount: "0.0000", MinConfidenceThreshold: "0.9000", CreatedAt: now},
		{PrincipalID: "p5-seed-x", PrincipalKey: "p5-z-agent", DisplayName: "Overwritten?", PositionID: "ADMIN",
			CreatedAt: now},
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := st.SeedPrincipals(ctx, []store.Principal{
		{PrincipalID: "p5-seed-c", PrincipalKey: "p5-s-bravo", DisplayName: "Changed", PositionID: "CASHIER", CreatedAt: now},
	}); err != nil {
		t.Fatalf("reseed: %v", err)
	}
	principals, err := st.Principals(ctx)
	if err != nil {
		t.Fatalf("principals: %v", err)
	}
	keys := make([]string, 0, len(principals))
	byKey := map[string]store.Principal{}
	for _, p := range principals {
		keys = append(keys, p.PrincipalKey)
		byKey[p.PrincipalKey] = p
	}
	if len(keys) < 5 || !sort.StringsAreSorted(keys) {
		t.Fatalf("principals are not ordered by key: %v", keys)
	}
	if p := byKey["p5-s-bravo"]; p.DisplayName != "Bravo" || p.PrincipalID != "p5-seed-b" {
		t.Fatalf("reseeding changed an existing row: %+v", p)
	}
	if p := byKey["p5-z-agent"]; p.DisplayName != "Seeded Agent" || p.PositionID != "AP_CLERK" {
		t.Fatalf("seeding changed an existing row: %+v", p)
	}
	if !byKey["p5-s-alpha"].IsHuman || byKey["p5-s-bravo"].IsHuman {
		t.Fatal("seeding lost is_human")
	}

	// The admin overview: principals by key, the newest 100 events, every
	// credential, the live sessions only.
	for i := 0; i < 103; i++ {
		if err := st.AppendAuthEvent(ctx, store.AuthEvent{Event: "P5_PROBE", PrincipalKey: "p5-m-agent",
			OccurredAt: now + 1000 + int64(i)}); err != nil {
			t.Fatalf("append probe %d: %v", i, err)
		}
	}
	expired := store.AuthSession{SessionID: store.TokenDigest("expired-token"), PrincipalID: humanID,
		CSRFHash: store.TokenDigest("csrf:expired"), CreatedAt: now, ExpiresAt: now + 10}
	if _, err := st.CompleteLogin(ctx, store.CompleteLoginCommand{
		PeerBucket: store.TokenDigest("ip:x"), UserBucket: store.TokenDigest("user:x"), Session: expired}); err != nil {
		t.Fatalf("expired session: %v", err)
	}
	live := store.AuthSession{SessionID: store.TokenDigest("live-token"), PrincipalID: agentID,
		CSRFHash: store.TokenDigest("csrf:live"), CreatedAt: now, ExpiresAt: now + 7200}
	if _, err := st.CompleteLogin(ctx, store.CompleteLoginCommand{
		PeerBucket: store.TokenDigest("ip:x"), UserBucket: store.TokenDigest("user:x"), Session: live}); err != nil {
		t.Fatalf("live session: %v", err)
	}
	overview, err = st.AdminOverview(ctx, now+20)
	if err != nil {
		t.Fatalf("overview: %v", err)
	}
	if len(overview.Principals) != len(principals) {
		t.Fatalf("overview lists %d principals, want %d", len(overview.Principals), len(principals))
	}
	prevKey := ""
	for i, p := range overview.Principals {
		if p.PrincipalKey < prevKey {
			t.Fatalf("overview principals are not ordered by key at %d: %q after %q", i, p.PrincipalKey, prevKey)
		}
		prevKey = p.PrincipalKey
	}
	if p := overview.Principals[0]; p.PrincipalKey != "p5-a-human" || !p.IsHuman || p.PositionID != "AUDITOR_READONLY" || p.Status != "SUSPENDED" {
		t.Fatalf("overview principal = %+v", p)
	}
	if len(overview.Events) != 100 {
		t.Fatalf("overview lists %d events, want the newest 100", len(overview.Events))
	}
	// Newest first: the last probe written (timestamp now+1102) leads.
	if e := overview.Events[0]; e.Event != "P5_PROBE" || e.Timestamp != now+1102 || e.PrincipalKey != "p5-m-agent" || e.EventID == "" {
		t.Fatalf("newest overview event = %+v, want the last P5_PROBE at %d", e, now+1102)
	}
	for i := 1; i < len(overview.Events); i++ {
		if overview.Events[i].Timestamp > overview.Events[i-1].Timestamp {
			t.Fatalf("overview events are not newest first at %d: %d after %d", i,
				overview.Events[i].Timestamp, overview.Events[i-1].Timestamp)
		}
	}
	var foundCred bool
	for _, c := range overview.Credentials {
		if c.CredentialID == cred.CredentialID {
			foundCred = true
			if c.PrincipalID != agentID || c.Prefix != "aas1.p5cred" || c.ExpiresAt != cred.ExpiresAt ||
				c.RevokedAt == nil || *c.RevokedAt != now+50 || c.LastUsedAt != nil {
				t.Fatalf("overview credential = %+v", c)
			}
		}
	}
	if !foundCred {
		t.Fatalf("the overview omits credential %s", cred.CredentialID)
	}
	liveIDs := map[string]bool{}
	for _, s := range overview.Sessions {
		liveIDs[s.SessionID] = true
		if s.PrincipalID == "" || s.ExpiresAt <= now+20 {
			t.Fatalf("overview lists a dead session: %+v", s)
		}
	}
	if !liveIDs[live.SessionID] {
		t.Fatal("the overview omits the live session")
	}
	if liveIDs[expired.SessionID] || liveIDs[store.TokenDigest("term-a")] {
		t.Fatal("the overview lists an expired or revoked session")
	}

	// Every provisioning files its event with its OWN generated id (the
	// reference's uuid4 default). An id shared across provisionings — a
	// constant, or none — would collide on the next one and refuse it.
	for i, key := range []string{"p5-c-agent", "p5-d-agent"} {
		if _, err := st.ProvisionPrincipal(ctx, store.ProvisionPrincipalCommand{
			Principal:   store.Principal{PrincipalKey: key, DisplayName: "Late agent " + key, PositionID: "AR_CLERK", CreatedAt: now + 2000 + int64(i)},
			EventDetail: "Local operator provisioning",
		}); err != nil {
			t.Fatalf("late provisioning %d: %v", i, err)
		}
	}
	overview, err = st.AdminOverview(ctx, now+2100)
	if err != nil {
		t.Fatalf("overview: %v", err)
	}
	seen := map[string]bool{}
	for _, key := range []string{"p5-d-agent", "p5-c-agent"} {
		e := overview.Events[0]
		for _, candidate := range overview.Events {
			if candidate.Event == "PRINCIPAL_PROVISIONED" && candidate.PrincipalKey == key {
				e = candidate
				break
			}
		}
		if e.Event != "PRINCIPAL_PROVISIONED" || e.PrincipalKey != key || len(e.EventID) != 36 || seen[e.EventID] {
			t.Fatalf("provisioning event for %s = %+v (already seen: %v), want its own uuid4", key, e, seen[e.EventID])
		}
		seen[e.EventID] = true
	}
}

// testResetPasswordIsOneTransaction (REQ-0035 review P2-28): reset-password
// changes the password, revokes the sessions and records the event
// together; when the event cannot be written nothing else changes.
func testResetPasswordIsOneTransaction(t *testing.T, newStore func(t *testing.T) store.Store) {
	ctx := context.Background()
	st, _ := open(t, newStore)
	const now = int64(1_790_000_000)
	humanID, err := st.ProvisionPrincipal(ctx, store.ProvisionPrincipalCommand{
		Principal: store.Principal{PrincipalKey: "rp-human", DisplayName: "Reset Human",
			PositionID: "AUDITOR_READONLY", IsHuman: true, CreatedAt: now},
		PasswordHash: p5HashV1})
	if err != nil {
		t.Fatal(err)
	}
	session := store.AuthSession{SessionID: store.TokenDigest("rp-s"), PrincipalID: humanID,
		CSRFHash: store.TokenDigest("csrf:rp-s"), CreatedAt: now, ExpiresAt: now + 3600}
	if _, err := st.CompleteLogin(ctx, store.CompleteLoginCommand{PeerBucket: store.TokenDigest("ip:rp"),
		UserBucket: store.TokenDigest("user:rp"), Session: session}); err != nil {
		t.Fatal(err)
	}
	if err := st.AppendAuthEvent(ctx, store.AuthEvent{EventID: "rp-event", Event: "NOTE", PrincipalKey: "rp-human", OccurredAt: now}); err != nil {
		t.Fatal(err)
	}
	// The event's ID is taken, so its insert fails and the reset rolls back.
	err = st.ResetPassword(ctx, store.ResetPasswordCommand{PrincipalID: humanID, PasswordHash: p5HashV2, At: now + 10,
		Event: store.AuthEvent{EventID: "rp-event", Event: "PASSWORD_RESET", PrincipalKey: "rp-human", OccurredAt: now + 10}})
	if err == nil {
		t.Fatal("reset with an unwritable event succeeded")
	}
	if hash, _ := st.PrincipalSecret(ctx, humanID); hash != p5HashV1 {
		t.Fatalf("password changed although the event failed")
	}
	if s, err := st.SessionByDigest(ctx, store.TokenDigest("rp-s")); err != nil || s.RevokedAt != nil {
		t.Fatalf("session revoked although the event failed: %+v %v", s, err)
	}
	if err := st.ResetPassword(ctx, store.ResetPasswordCommand{PrincipalID: humanID, PasswordHash: p5HashV2, At: now + 20,
		Event: store.AuthEvent{Event: "PASSWORD_RESET", PrincipalKey: "rp-human", OccurredAt: now + 20}}); err != nil {
		t.Fatalf("reset: %v", err)
	}
	if hash, _ := st.PrincipalSecret(ctx, humanID); hash != p5HashV2 {
		t.Fatal("password not changed")
	}
	if s, err := st.SessionByDigest(ctx, store.TokenDigest("rp-s")); err != nil || s.RevokedAt == nil || *s.RevokedAt != now+20 {
		t.Fatalf("session after reset = %+v %v, want revoked", s, err)
	}
}
