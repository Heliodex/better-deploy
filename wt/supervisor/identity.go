// Platform users, password hashing and persisted sessions.
// Apps opt in with app.json identity: "platform"; the supervisor then injects signed user headers on proxied requests.

package main

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
)

type (
	identitySession struct {
		ID string `json:"id"`
		UserID string `json:"userId"`
		TokenHash string `json:"tokenHash"`
		CSRF string `json:"csrf"`
		CreatedAt time.Time `json:"createdAt"`
		ExpiresAt time.Time `json:"expiresAt"`
		LastSeenAt time.Time `json:"lastSeenAt"`
	}

	// identityUser is the persisted record. Only a PBKDF2 hash is stored.
	identityUser struct {
		ID string `json:"id"`
		Email string `json:"email"`
		Name string `json:"name"`
		Groups []string `json:"groups,omitempty"`
		Password string `json:"password"`
		Disabled bool `json:"disabled,omitempty"`
		CreatedAt time.Time `json:"createdAt"`
		UpdatedAt time.Time `json:"updatedAt"`
	}

	identityStore struct {
		dir string
		mu sync.Mutex
		users map[string]*identityUser
		byEmail map[string]string
		sessions map[string]*identitySession
	}

	// identityUserInfo is the public view; it never includes the password hash.
	identityUserInfo struct {
		ID string `json:"id"`
		Email string `json:"email"`
		Name string `json:"name"`
		Groups []string `json:"groups"`
		Disabled bool `json:"disabled,omitempty"`
		CreatedAt time.Time `json:"createdAt"`
	}
)

const (
	identityDirName = ".identity"
	identityUsersName = "users.json"
	identitySessionsName = "sessions.json"
	identityModePlatform = "platform"
	identityCookieName = "wt_user"
	identityCSRFHeader = "X-Csrf-Token"
	identitySessionTTL = 30 * 24 * time.Hour
	identityPasswordIter = 600_000
	identityPasswordMin = 10
	identityPasswordMax = 1_024
	identityEmailMax = 254
	identityNameMax = 100
	identityGroupMax = 32
	identityGroupBytes = 64
	identityMaxUsers = 10_000
	identityMaxSessions = 100_000
	identityMaxUserSessions = 100
	identityVersion = 1
	identitySecretEnv = "WT_IDENTITY_SECRET" //nolint:gosec // Environment variable name, not a credential.
	identityUserIDHeader = "X-WT-User-Id"
	identityUserEmail = "X-WT-User-Email"
	identityUserName = "X-WT-User-Name"
	identityUserGroups = "X-WT-User-Groups"
	identityUserSignatureHeader = "X-WT-User-Signature"
	identityHeaderPrefix = "X-WT-User-"
)

var (
	errIdentityUserExists = errors.New("a user with that email already exists")
	errIdentityNoUser = errors.New("unknown email or password")
	errIdentityDisabled = errors.New("this user is disabled")
	errIdentityNoSession = errors.New("sign in required")
	errIdentityCSRF = errors.New("invalid CSRF token")
	errIdentityUserMissing = errors.New("user not found")
	errIdentityPassword = errors.New("password must be between 10 and 1024 characters")
	errIdentityEmail = errors.New("enter a valid email address")
	errIdentityName = errors.New("enter a name")
	errIdentityGroups = errors.New("groups are invalid")
	// identityDummyHash is verified for unknown emails so a miss costs as much as a real password check.
	identityDummyHash = sync.OnceValue(func() string {
		hash, err := hashIdentityPassword("timing-equaliser-password")
		if err != nil {
			return ""
		}

		return hash
	})
)

// deleteSession removes a session by its raw token.
func (s *identityStore) deleteSession(token string) error {
	if token == "" {
		return nil
	}

	hash := identityTokenHash(token)

	s.mu.Lock()

	defer s.mu.Unlock()

	session, ok := s.sessions[hash]
	if !ok {
		return nil
	}

	delete(s.sessions, hash)

	if err := s.saveSessionsLocked(); err != nil {
		s.sessions[hash] = session

		return err
	}

	return nil
}

// deleteUserSessionsLocked removes and saves away every session for one user, keeping them when the save fails. The caller holds the lock.
func (s *identityStore) deleteUserSessionsLocked(userID string) error {
	previous := maps.Clone(s.sessions)

	maps.DeleteFunc(s.sessions, func(_ string, session *identitySession) bool {
		return session.UserID == userID
	})

	if len(s.sessions) == len(previous) {
		return nil
	}

	if err := s.saveSessionsLocked(); err != nil {
		s.sessions = previous

		return err
	}

	return nil
}

func (s *identityStore) deleteUser(id string) error {
	s.mu.Lock()

	defer s.mu.Unlock()

	user, ok := s.users[id]
	if !ok {
		return errIdentityUserMissing
	}

	// Sessions go first, so a failure in between signs the user out rather than leaving stale sessions behind.
	if err := s.deleteUserSessionsLocked(id); err != nil {
		return err
	}

	delete(s.users, id)
	delete(s.byEmail, user.Email)

	if err := s.saveUsersLocked(); err != nil {
		s.users[id] = user
		s.byEmail[user.Email] = id

		return err
	}

	return nil
}

// replaceUserLocked swaps in a user's changed record, keeping the old one when the save fails. The caller holds the lock.
func (s *identityStore) replaceUserLocked(next identityUser) error {
	current := s.users[next.ID]
	s.users[next.ID] = &next

	if err := s.saveUsersLocked(); err != nil {
		s.users[next.ID] = current

		return err
	}

	return nil
}

func (s *identityStore) setPassword(id, password string) error {
	hash, err := hashIdentityPassword(password)
	if err != nil {
		return err
	}

	s.mu.Lock()

	defer s.mu.Unlock()

	user, ok := s.users[id]
	if !ok {
		return errIdentityUserMissing
	}

	if err := s.deleteUserSessionsLocked(id); err != nil {
		return err
	}

	next := *user
	next.Password = hash
	next.UpdatedAt = time.Now().UTC()

	return s.replaceUserLocked(next)
}

// trimSessionsLocked drops the oldest of the given sessions until at most keep remain. The caller holds the lock.
func (s *identityStore) trimSessionsLocked(sessions []*identitySession, keep int) {
	if len(sessions) <= keep {
		return
	}

	slices.SortFunc(sessions, func(a, b *identitySession) int {
		return a.CreatedAt.Compare(b.CreatedAt)
	})

	for _, session := range sessions[:len(sessions)-keep] {
		delete(s.sessions, session.TokenHash)
	}
}

// makeSessionRoomLocked drops expired sessions, then the oldest ones, so one more fits within the per-user and total caps. The caller holds the lock.
func (s *identityStore) makeSessionRoomLocked(userID string, now time.Time) {
	var owned []*identitySession

	for hash, session := range s.sessions {
		if session.ExpiresAt.Before(now) {
			delete(s.sessions, hash)
			continue
		}

		if session.UserID == userID {
			owned = append(owned, session)
		}
	}

	s.trimSessionsLocked(owned, identityMaxUserSessions-1)

	if len(s.sessions) >= identityMaxSessions {
		s.trimSessionsLocked(slices.Collect(maps.Values(s.sessions)), identityMaxSessions-1)
	}
}

// newSession returns the raw token and CSRF value for a user whose password was just checked; only the token hash is stored.
func (s *identityStore) newSession(user identityUser) (string, *identitySession, error) {
	token, err := newIdentityToken(32)
	if err != nil {
		return "", nil, err
	}

	csrf, err := newIdentityToken(16)
	if err != nil {
		return "", nil, err
	}

	now := time.Now().UTC()
	session := &identitySession{
		ID: "ses_" + csrf[:16],
		UserID: user.ID,
		TokenHash: identityTokenHash(token),
		CSRF: csrf,
		CreatedAt: now,
		ExpiresAt: now.Add(identitySessionTTL),
		LastSeenAt: now,
	}

	s.mu.Lock()

	defer s.mu.Unlock()

	// The password was checked without the lock, so the user may have been reset, disabled or deleted since.
	if current := s.users[user.ID]; current == nil || current.Disabled || current.Password != user.Password {
		return "", nil, errIdentityNoUser
	}

	previous := maps.Clone(s.sessions)

	s.makeSessionRoomLocked(user.ID, now)

	s.sessions[session.TokenHash] = session

	if err := s.saveSessionsLocked(); err != nil {
		s.sessions = previous

		return "", nil, err
	}

	return token, session, nil
}

func (u identityUser) info() identityUserInfo {
	groups := u.Groups
	if groups == nil {
		groups = []string{}
	}

	return identityUserInfo{
		ID: u.ID,
		Email: u.Email,
		Name: u.Name,
		Groups: groups,
		Disabled: u.Disabled,
		CreatedAt: u.CreatedAt,
	}
}

func (s *identityStore) listUsers() []identityUserInfo {
	s.mu.Lock()

	defer s.mu.Unlock()

	ids := make([]string, 0, len(s.users))

	for id := range s.users {
		ids = append(ids, id)
	}

	slices.Sort(ids)

	out := make([]identityUserInfo, 0, len(ids))

	for _, id := range ids {
		out = append(out, s.users[id].info())
	}

	return out
}

// session resolves a raw token to its session and user, dropping expired or disabled entries.
func (s *identityStore) session(token string) (identitySession, identityUserInfo, error) {
	if token == "" {
		return identitySession{}, identityUserInfo{}, errIdentityNoSession
	}

	hash := identityTokenHash(token)
	now := time.Now().UTC()

	s.mu.Lock()

	session, ok := s.sessions[hash]
	if !ok {
		s.mu.Unlock()
		return identitySession{}, identityUserInfo{}, errIdentityNoSession
	}

	if session.ExpiresAt.Before(now) {
		delete(s.sessions, hash)

		_ = s.saveSessionsLocked()

		s.mu.Unlock()

		return identitySession{}, identityUserInfo{}, errIdentityNoSession
	}

	session.LastSeenAt = now
	user, ok := s.users[session.UserID]

	if !ok || user.Disabled {
		delete(s.sessions, hash)

		_ = s.saveSessionsLocked()

		s.mu.Unlock()

		return identitySession{}, identityUserInfo{}, errIdentityNoSession
	}

	cloned := *session
	info := user.info()

	s.mu.Unlock()

	return cloned, info, nil
}

func (s *identityStore) user(id string) (identityUserInfo, bool) {
	s.mu.Lock()

	defer s.mu.Unlock()

	user, ok := s.users[id]
	if !ok {
		return identityUserInfo{}, false
	}

	return user.info(), true
}

func newIdentityStore(stateDir string) (*identityStore, error) {
	dir := filepath.Join(stateDir, identityDirName)

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("identity dir: %w", err)
	}

	store := &identityStore{
		dir: dir,
		users: map[string]*identityUser{},
		byEmail: map[string]string{},
		sessions: map[string]*identitySession{},
	}

	if err := store.loadUsers(); err != nil {
		return nil, err
	}

	if err := store.loadSessions(); err != nil {
		return nil, err
	}

	return store, nil
}

// normaliseIdentityEmail lowercases and validates a platform user email.
func normaliseIdentityEmail(value string) (string, error) {
	value = strings.ToLower(strings.TrimSpace(value))

	if len(value) < 3 || len(value) > identityEmailMax || strings.Count(value, "@") != 1 {
		return "", errIdentityEmail
	}

	if local, domain, _ := strings.Cut(value, "@"); local == "" || domain == "" || strings.Contains(value, " ") || strings.ContainsFunc(value, unicode.IsControl) || !strings.Contains(domain, ".") {
		return "", errIdentityEmail
	}

	return value, nil
}

// authenticate checks the password before reporting a disabled account, and always runs one password check, so the response reveals neither whether an email exists nor whether it is disabled without the password.
func (s *identityStore) authenticate(email, password string) (identityUser, error) {
	email, err := normaliseIdentityEmail(email)
	if err != nil {
		return identityUser{}, errIdentityNoUser
	}

	user := identityUser{
		Password: identityDummyHash(),
	}

	s.mu.Lock()

	id, found := s.byEmail[email]
	if found {
		user = *s.users[id]
	}
	s.mu.Unlock()

	if !verifyIdentityPassword(user.Password, password) || !found {
		return identityUser{}, errIdentityNoUser
	}

	if user.Disabled {
		return identityUser{}, errIdentityDisabled
	}

	return user, nil
}

// normaliseIdentityGroups trims, deduplicates and sorts group names.
func normaliseIdentityGroups(groups []string) ([]string, error) {
	if len(groups) > identityGroupMax {
		return nil, errIdentityGroups
	}

	out := make([]string, 0, len(groups))
	seen := map[string]struct{}{}

	for _, group := range groups {
		group = strings.TrimSpace(group)

		if group == "" {
			continue
		}

		if len(group) > identityGroupBytes || strings.Contains(group, ",") || strings.ContainsFunc(group, unicode.IsControl) {
			return nil, errIdentityGroups
		}

		if _, ok := seen[group]; ok {
			continue
		}

		seen[group] = struct{}{}
		out = append(out, group)
	}

	slices.Sort(out)

	return out, nil
}

// normaliseIdentityName trims and bounds a display name. Names travel in request headers, so control characters are rejected.
func normaliseIdentityName(value string) (string, error) {
	value = strings.TrimSpace(value)

	if value == "" || len(value) > identityNameMax || strings.ContainsFunc(value, unicode.IsControl) {
		return "", errIdentityName
	}

	return value, nil
}

func (s *identityStore) createUser(email, name, password string, groups []string) (identityUserInfo, error) {
	email, err := normaliseIdentityEmail(email)
	if err != nil {
		return identityUserInfo{}, err
	}

	name, err = normaliseIdentityName(name)
	if err != nil {
		return identityUserInfo{}, err
	}

	groups, err = normaliseIdentityGroups(groups)
	if err != nil {
		return identityUserInfo{}, err
	}

	hash, err := hashIdentityPassword(password)
	if err != nil {
		return identityUserInfo{}, err
	}

	s.mu.Lock()

	defer s.mu.Unlock()

	if len(s.users) >= identityMaxUsers {
		return identityUserInfo{}, fmt.Errorf("at most %d users are allowed", identityMaxUsers)
	}

	if _, ok := s.byEmail[email]; ok {
		return identityUserInfo{}, errIdentityUserExists
	}

	id, err := newIdentityToken(12)
	if err != nil {
		return identityUserInfo{}, err
	}

	now := time.Now().UTC()
	user := &identityUser{
		ID: "usr_" + id,
		Email: email,
		Name: name,
		Groups: groups,
		Password: hash,
		CreatedAt: now,
		UpdatedAt: now,
	}
	s.users[user.ID] = user
	s.byEmail[email] = user.ID

	if err := s.saveUsersLocked(); err != nil {
		delete(s.users, user.ID)
		delete(s.byEmail, email)

		return identityUserInfo{}, err
	}

	return user.info(), nil
}

func (s *identityStore) updateUser(id, name string, groups []string, disabled *bool) (identityUserInfo, error) {
	name, err := normaliseIdentityName(name)
	if err != nil {
		return identityUserInfo{}, err
	}

	groups, err = normaliseIdentityGroups(groups)
	if err != nil {
		return identityUserInfo{}, err
	}

	s.mu.Lock()

	defer s.mu.Unlock()

	user, ok := s.users[id]
	if !ok {
		return identityUserInfo{}, errIdentityUserMissing
	}

	next := *user
	next.Name = name
	next.Groups = groups
	next.UpdatedAt = time.Now().UTC()

	if disabled != nil {
		next.Disabled = *disabled
	}

	if next.Disabled {
		if err := s.deleteUserSessionsLocked(id); err != nil {
			return identityUserInfo{}, err
		}
	}

	if err := s.replaceUserLocked(next); err != nil {
		return identityUserInfo{}, err
	}

	return next.info(), nil
}
