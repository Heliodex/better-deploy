package main

import (
	"os"
	"testing"
)

func testIdentityStore(t *testing.T) (*identityStore, string, identityUserInfo) {
	t.Helper()

	dir := t.TempDir()

	store, err := newIdentityStore(dir)
	if err != nil {
		t.Fatal(err)
	}

	user, err := store.createUser("ada@example.com", "Ada", "correct horse battery", nil)
	if err != nil {
		t.Fatal(err)
	}

	return store, dir, user
}

func TestIdentityDisableRevokesSessionsOnDisk(t *testing.T) {
	store, dir, user := testIdentityStore(t)

	token, _, err := store.newSession(*store.users[user.ID])
	if err != nil {
		t.Fatal(err)
	}

	disabled, enabled := true, false

	if _, err := store.updateUser(user.ID, "Ada", nil, &disabled); err != nil {
		t.Fatal(err)
	}

	store, err = newIdentityStore(dir)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := store.updateUser(user.ID, "Ada", nil, &enabled); err != nil {
		t.Fatal(err)
	}

	if _, _, err := store.session(token); err == nil {
		t.Error("a session from before the disable works after a restart and re-enable")
	}
}

func TestIdentityLoginDoesNotOutliveReset(t *testing.T) {
	store, _, user := testIdentityStore(t)

	checked, err := store.authenticate("ada@example.com", "correct horse battery")
	if err != nil {
		t.Fatal(err)
	}

	if err := store.setPassword(user.ID, "a brand new password"); err != nil {
		t.Fatal(err)
	}

	if _, _, err := store.newSession(checked); err == nil {
		t.Error("a login checked before the reset still got a session")
	}
}

func TestIdentityFailedSaveKeepsState(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}

	store, _, user := testIdentityStore(t)

	token, _, err := store.newSession(*store.users[user.ID])
	if err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(store.dir, 0o500); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = os.Chmod(store.dir, 0o700)
	})

	disabled := true

	if _, err := store.updateUser(user.ID, "Grace", nil, &disabled); err == nil {
		t.Error("update succeeded without a save")
	}

	if err := store.setPassword(user.ID, "a brand new password"); err == nil {
		t.Error("password change succeeded without a save")
	}

	if err := store.deleteSession(token); err == nil {
		t.Error("logout succeeded without a save")
	}

	if err := store.deleteUser(user.ID); err == nil {
		t.Error("delete succeeded without a save")
	}

	if got, ok := store.user(user.ID); !ok || got.Name != "Ada" || got.Disabled {
		t.Errorf("user after failed saves = %+v, %v; want it unchanged", got, ok)
	}

	if _, _, err := store.session(token); err != nil {
		t.Errorf("session after failed saves: %v", err)
	}

	if _, err := store.authenticate("ada@example.com", "correct horse battery"); err != nil {
		t.Errorf("old password after failed saves: %v", err)
	}
}

func TestIdentityRejectsControlCharacters(t *testing.T) {
	store, _, user := testIdentityStore(t)

	if _, err := store.updateUser(user.ID, "Ada\nLovelace", nil, nil); err == nil {
		t.Error("a name with a newline was accepted")
	}

	if _, err := store.updateUser(user.ID, "Ada", []string{"admins\x00"}, nil); err == nil {
		t.Error("a group with a NUL was accepted")
	}

	if _, err := store.createUser("a\x7fb@example.com", "Ada", "correct horse battery", nil); err == nil {
		t.Error("an email with a control character was accepted")
	}
}
