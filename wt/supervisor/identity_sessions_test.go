package main

import (
	"fmt"
	"testing"
	"time"
)

// fillSessions adds count live sessions for one user, oldest first.
func fillSessions(store *identityStore, userID string, count int) {
	start := time.Now().Add(-time.Hour)

	for i := range count {
		hash := fmt.Sprintf("%s-%d", userID, i)
		store.sessions[hash] = &identitySession{
			ID: hash,
			UserID: userID,
			TokenHash: hash,
			CSRF: "x",
			CreatedAt: start.Add(time.Duration(i) * time.Millisecond),
			ExpiresAt: start.Add(identitySessionTTL),
		}
	}
}

func TestIdentitySessionCaps(t *testing.T) {
	store, _, user := testIdentityStore(t)

	fillSessions(store, user.ID, 500)
	fillSessions(store, "other", identityMaxSessions-500)

	token, _, err := store.newSession(*store.users[user.ID])
	if err != nil {
		t.Fatal(err)
	}

	if _, _, err := store.session(token); err != nil {
		t.Errorf("new session was evicted: %v", err)
	}

	var owned int

	for _, session := range store.sessions {
		if session.UserID == user.ID {
			owned++
		}
	}

	if owned != 100 {
		t.Errorf("user has %d sessions, want the cap of 100", owned)
	}

	fillSessions(store, "other", identityMaxSessions)

	if _, _, err := store.newSession(*store.users[user.ID]); err != nil {
		t.Fatal(err)
	}

	if got := len(store.sessions); got != identityMaxSessions {
		t.Errorf("store has %d sessions, want at most %d", got, identityMaxSessions)
	}
}

func TestIdentitySessionsOverCapStillLoad(t *testing.T) {
	store, dir, user := testIdentityStore(t)

	fillSessions(store, user.ID, identityMaxSessions+1)

	if err := store.saveSessionsLocked(); err != nil {
		t.Fatal(err)
	}

	store, err := newIdentityStore(dir)
	if err != nil {
		t.Fatalf("too many sessions stopped the store from loading: %v", err)
	}

	if got := len(store.sessions); got != identityMaxSessions {
		t.Errorf("loaded %d sessions, want %d", got, identityMaxSessions)
	}

	if store.sessions[user.ID+"-0"] != nil {
		t.Error("the oldest session was kept")
	}
}
