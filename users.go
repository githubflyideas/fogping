package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	roleAdmin        = "admin"
	roleReadonly     = "readonly"
	userSourceCLI    = "cli"
	userSourceLocal  = "local"
	userSourceSynced = "synced"

	pbkdf2Iterations = 600000
	pbkdf2SaltBytes  = 16
	pbkdf2KeyBytes   = 32

	// Precomputed PBKDF2-HMAC-SHA256 hash at 600,000 iterations used when a login
	// names an unknown user, so response timing matches a real password check.
	dummyPBKDF2Hash = "pbkdf2-sha256$600000$000102030405060708090a0b0c0d0e0f$c5d2460186f7233c927e7db2dcc703c0e500b653ca82273b7bfad8045d85a470"
)

var (
	errUserExists           = errors.New("username already exists")
	errUserNotFound         = errors.New("account not found")
	errLastAdmin            = errors.New("cannot remove or demote the last admin account")
	errCannotDeleteSelf     = errors.New("cannot delete the currently signed-in account")
	errFirstUserMustBeAdmin = errors.New("the first account must have the admin role")
	errWrongCurrentPassword = errors.New("current password is incorrect")
	errAccountsSynced       = errors.New("accounts are managed on the cluster leader; sign in there to change them")
)

// LocalUser is one account persisted in <DataDir>/users.json.
type LocalUser struct {
	ID           int64  `json:"id"`
	Username     string `json:"username"`
	Role         string `json:"role"`
	PasswordHash string `json:"password_hash"`
	CreatedAt    int64  `json:"created_at"`
	UpdatedAt    int64  `json:"updated_at"`
}

type userFilePayload struct {
	Version int         `json:"version"`
	NextID  int64       `json:"next_id"`
	Users   []LocalUser `json:"users"`
	// AccountsVersion rises on every account change on the authoritative
	// host (standalone or cluster leader). A follower stores the leader's
	// version with its replica, so the whole table can be compared and
	// replaced as one unit (docs/CLUSTER.md).
	AccountsVersion int64 `json:"accounts_version,omitempty"`
	// Synced marks a follower's read-only replica of the leader's table.
	// It is cleared when the host leaves the cluster or becomes leader:
	// the replica then becomes this host's own table, version included.
	Synced bool `json:"synced,omitempty"`
}

// accountsSnapshot is the whole account table as a leader hands it to a
// follower inside the configuration pull (cluster_leader.go). Password
// hashes travel with it: a follower must be able to sign the same people
// in while the leader is away. That makes the node token and the leader
// address as sensitive as the hashes, and weak passwords crackable from
// any follower's users.json; docs/CLUSTER.md says so plainly.
type accountsSnapshot struct {
	Version int64       `json:"version"`
	NextID  int64       `json:"next_id"`
	Users   []LocalUser `json:"users"`
}

// UserStore holds web-managed local accounts in memory and persists them
// atomically to <DataDir>/users.json (mode 0600), independent of the monitoring
// SQLite database.
type UserStore struct {
	mu              sync.Mutex
	path            string
	nextID          int64
	users           []LocalUser
	accountsVersion int64
	synced          bool
}

func newMemoryUserStore() *UserStore {
	return &UserStore{nextID: 1}
}

// openUserStore loads accounts from path. Missing file is normal (no local
// accounts yet); any read, parse, or validation error fails closed.
func openUserStore(path string) (*UserStore, error) {
	if path == "" {
		return newMemoryUserStore(), nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &UserStore{path: path, nextID: 1}, nil
		}
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	var p userFilePayload
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if p.Version != 0 && p.Version != 1 {
		return nil, fmt.Errorf("unsupported users file version %d", p.Version)
	}
	maxID, err := validateLocalUsers(p.Users)
	if err != nil {
		return nil, err
	}
	nextID := p.NextID
	if nextID <= maxID {
		nextID = maxID + 1
	}
	if nextID < 1 {
		nextID = 1
	}
	out := make([]LocalUser, len(p.Users))
	copy(out, p.Users)
	if p.AccountsVersion < 0 {
		return nil, fmt.Errorf("invalid accounts version %d", p.AccountsVersion)
	}
	return &UserStore{path: path, nextID: nextID, users: out,
		accountsVersion: p.AccountsVersion, synced: p.Synced}, nil
}

// maxLocalUsers bounds a table a leader hands a follower (and a users.json
// read at start): far above any real team, far below a memory problem.
const maxLocalUsers = 10000

// validateLocalUsers checks a whole account table, from disk or from a
// leader, and returns the largest id in it. Anything off fails closed:
// a half-understood table must never become who can sign in.
func validateLocalUsers(users []LocalUser) (int64, error) {
	if len(users) > maxLocalUsers {
		return 0, fmt.Errorf("too many accounts: %d (at most %d)", len(users), maxLocalUsers)
	}
	seenName := make(map[string]bool, len(users))
	seenID := make(map[int64]bool, len(users))
	var maxID int64
	for _, u := range users {
		if u.ID <= 0 || seenID[u.ID] {
			return 0, fmt.Errorf("invalid or duplicate user id %d", u.ID)
		}
		if err := validUsername(u.Username); err != nil {
			return 0, fmt.Errorf("invalid username %q: %w", u.Username, err)
		}
		if seenName[u.Username] {
			return 0, fmt.Errorf("duplicate username %q", u.Username)
		}
		if !validRole(u.Role) {
			return 0, fmt.Errorf("invalid role %q for %q", u.Role, u.Username)
		}
		if !validPasswordHash(u.PasswordHash) {
			return 0, fmt.Errorf("invalid password hash for %q", u.Username)
		}
		seenID[u.ID] = true
		seenName[u.Username] = true
		if u.ID > maxID {
			maxID = u.ID
		}
	}
	return maxID, nil
}

// validPasswordHash checks the stored form without running PBKDF2:
// pbkdf2-sha256$iterations$salt-hex$key-hex, with the same bounds
// verifyPassword accepts.
func validPasswordHash(encoded string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2-sha256" {
		return false
	}
	iter, err := strconv.Atoi(parts[1])
	if err != nil || iter < 10000 || iter > 2000000 {
		return false
	}
	salt, err := hex.DecodeString(parts[2])
	if err != nil || len(salt) < 8 || len(salt) > 64 {
		return false
	}
	key, err := hex.DecodeString(parts[3])
	return err == nil && len(key) >= 16 && len(key) <= 64
}

func pbkdf2SHA256(password, salt []byte, iter, keyLen int) []byte {
	hashLen := sha256.Size
	numBlocks := (keyLen + hashLen - 1) / hashLen
	dk := make([]byte, 0, numBlocks*hashLen)
	var blockBuf [4]byte
	for block := 1; block <= numBlocks; block++ {
		blockBuf[0] = byte(block >> 24)
		blockBuf[1] = byte(block >> 16)
		blockBuf[2] = byte(block >> 8)
		blockBuf[3] = byte(block)
		mac := hmac.New(sha256.New, password)
		mac.Write(salt)
		mac.Write(blockBuf[:])
		u := mac.Sum(nil)
		t := make([]byte, len(u))
		copy(t, u)
		for i := 1; i < iter; i++ {
			mac.Reset()
			mac.Write(u)
			u = mac.Sum(u[:0])
			for j := range t {
				t[j] ^= u[j]
			}
		}
		dk = append(dk, t...)
	}
	return dk[:keyLen]
}

func hashPassword(pass string) (string, error) {
	salt := make([]byte, pbkdf2SaltBytes)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	dk := pbkdf2SHA256([]byte(pass), salt, pbkdf2Iterations, pbkdf2KeyBytes)
	return fmt.Sprintf("pbkdf2-sha256$%d$%s$%s",
		pbkdf2Iterations, hex.EncodeToString(salt), hex.EncodeToString(dk)), nil
}

func verifyPassword(pass, encoded string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2-sha256" {
		return false
	}
	iter, err := strconv.Atoi(parts[1])
	if err != nil || iter < 10000 || iter > 2000000 {
		return false
	}
	salt, err := hex.DecodeString(parts[2])
	if err != nil || len(salt) == 0 {
		return false
	}
	want, err := hex.DecodeString(parts[3])
	if err != nil || len(want) == 0 {
		return false
	}
	got := pbkdf2SHA256([]byte(pass), salt, iter, len(want))
	return subtle.ConstantTimeCompare(got, want) == 1
}

func validUsername(name string) error {
	if len(name) < 2 || len(name) > 64 {
		return errors.New("username must be 2 to 64 characters")
	}
	for _, r := range name {
		if !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' || r == '.' || r == '@') {
			return errors.New("username may contain only letters, digits, _, -, ., and @")
		}
	}
	return nil
}

func validRole(role string) bool {
	return role == roleAdmin || role == roleReadonly
}

func validPassword(pass string) error {
	n := len([]rune(pass))
	if n < minPasswordLen || n > 128 {
		return fmt.Errorf("password must be %d to 128 characters", minPasswordLen)
	}
	return nil
}

func (u *UserStore) HasUsers() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.users) > 0
}

func (u *UserStore) Count() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.users)
}

// IsSynced reports whether this table is a follower's read-only replica.
func (u *UserStore) IsSynced() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.synced
}

// AccountsVersion is the table's version: the leader's, on a replica.
func (u *UserStore) AccountsVersion() int64 {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.accountsVersion
}

// snapshot is the whole table, for a leader to hand to a follower.
func (u *UserStore) snapshot() accountsSnapshot {
	u.mu.Lock()
	defer u.mu.Unlock()
	users := make([]LocalUser, len(u.users))
	copy(users, u.users)
	sort.Slice(users, func(i, j int) bool { return users[i].ID < users[j].ID })
	return accountsSnapshot{Version: u.accountsVersion, NextID: u.nextID, Users: users}
}

// applySynced replaces the whole table with the leader's, as one unit, and
// marks it a read-only replica. The leader is the only authority while this
// host follows it, so the leader's table wins whatever was here before —
// including on rejoining, and including an empty table. An identical table
// is left untouched. Sessions are not revoked here: sessionOf checks the
// account and its password hash on every request, so a deleted account or
// a changed password ends its sessions at the next request after a sync.
func (u *UserStore) applySynced(snap accountsSnapshot) (bool, error) {
	if snap.Version < 0 {
		return false, fmt.Errorf("invalid accounts version %d", snap.Version)
	}
	maxID, err := validateLocalUsers(snap.Users)
	if err != nil {
		return false, err
	}
	nextID := snap.NextID
	if nextID <= maxID {
		nextID = maxID + 1
	}
	if nextID < 1 {
		nextID = 1
	}
	users := make([]LocalUser, len(snap.Users))
	copy(users, snap.Users)
	sort.Slice(users, func(i, j int) bool { return users[i].ID < users[j].ID })

	u.mu.Lock()
	defer u.mu.Unlock()
	if u.synced && u.accountsVersion == snap.Version && u.nextID == nextID &&
		len(u.users) == len(users) {
		same := true
		for i := range users {
			if u.users[i] != users[i] {
				same = false
				break
			}
		}
		if same {
			return false, nil
		}
	}
	prevUsers, prevNext, prevVer, prevSynced := u.users, u.nextID, u.accountsVersion, u.synced
	u.users, u.nextID, u.accountsVersion, u.synced = users, nextID, snap.Version, true
	if err := u.saveLocked(); err != nil {
		u.users, u.nextID, u.accountsVersion, u.synced = prevUsers, prevNext, prevVer, prevSynced
		return false, err
	}
	return true, nil
}

// makeAuthoritative turns a replica into this host's own table, keeping
// its accounts and version: leaving a cluster keeps the accounts working
// on their own, and a host promoted to leader goes on from the version it
// had, so the next change is version+1, never a restart from zero.
func (u *UserStore) makeAuthoritative() error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if !u.synced {
		return nil
	}
	u.synced = false
	if err := u.saveLocked(); err != nil {
		u.synced = true
		return err
	}
	return nil
}

func (u *UserStore) List() []LocalUser {
	u.mu.Lock()
	defer u.mu.Unlock()
	out := make([]LocalUser, len(u.users))
	copy(out, u.users)
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (u *UserStore) Get(username string) (LocalUser, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, usr := range u.users {
		if usr.Username == username {
			return usr, true
		}
	}
	return LocalUser{}, false
}

func (u *UserStore) GetByID(id int64) (LocalUser, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, usr := range u.users {
		if usr.ID == id {
			return usr, true
		}
	}
	return LocalUser{}, false
}

func (u *UserStore) adminCountLocked() int {
	n := 0
	for _, usr := range u.users {
		if usr.Role == roleAdmin {
			n++
		}
	}
	return n
}

func (u *UserStore) saveLocked() error {
	if u.path == "" {
		return nil
	}
	dir := filepath.Dir(u.path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	users := u.users
	if users == nil {
		users = []LocalUser{}
	}
	b, err := json.MarshalIndent(userFilePayload{
		Version:         1,
		NextID:          u.nextID,
		Users:           users,
		AccountsVersion: u.accountsVersion,
		Synced:          u.synced,
	}, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	tmp, err := os.CreateTemp(dir, ".users-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		tmp.Close()
		os.Remove(tmpName)
	}
	if err := tmp.Chmod(0600); err != nil {
		cleanup()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, u.path); err != nil {
		os.Remove(tmpName)
		return err
	}
	return nil
}

func (u *UserStore) Create(username, password, role string, cliUsers map[string]string) (LocalUser, error) {
	if u.IsSynced() {
		return LocalUser{}, errAccountsSynced
	}
	username = strings.TrimSpace(username)
	if err := validUsername(username); err != nil {
		return LocalUser{}, err
	}
	if !validRole(role) {
		return LocalUser{}, errors.New("role must be admin or readonly")
	}
	if err := validPassword(password); err != nil {
		return LocalUser{}, err
	}
	if _, exists := cliUsers[username]; exists {
		return LocalUser{}, errUserExists
	}
	hash, err := hashPassword(password)
	if err != nil {
		return LocalUser{}, err
	}

	u.mu.Lock()
	defer u.mu.Unlock()
	if u.synced {
		return LocalUser{}, errAccountsSynced
	}
	if len(cliUsers) == 0 && len(u.users) == 0 && role != roleAdmin {
		return LocalUser{}, errFirstUserMustBeAdmin
	}
	for _, existing := range u.users {
		if existing.Username == username {
			return LocalUser{}, errUserExists
		}
	}
	now := time.Now().Unix()
	created := LocalUser{
		ID:           u.nextID,
		Username:     username,
		Role:         role,
		PasswordHash: hash,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	prevNext, prevVer := u.nextID, u.accountsVersion
	u.nextID++
	u.accountsVersion++
	u.users = append(u.users, created)
	if err := u.saveLocked(); err != nil {
		u.users = u.users[:len(u.users)-1]
		u.nextID, u.accountsVersion = prevNext, prevVer
		return LocalUser{}, err
	}
	return created, nil
}

// indexOfIDLocked / indexOfNameLocked find an account; -1 when absent.
// Callers hold u.mu.
func (u *UserStore) indexOfIDLocked(id int64) int {
	for i := range u.users {
		if u.users[i].ID == id {
			return i
		}
	}
	return -1
}

func (u *UserStore) indexOfNameLocked(name string) int {
	for i := range u.users {
		if u.users[i].Username == name {
			return i
		}
	}
	return -1
}

// hashNewPassword validates and hashes a replacement password; "" means
// keep the current one.
func hashNewPassword(newPassword string) (string, error) {
	if newPassword == "" {
		return "", nil
	}
	if err := validPassword(newPassword); err != nil {
		return "", err
	}
	return hashPassword(newPassword)
}

func (u *UserStore) Update(id int64, role, newPassword string, cliAdminCount int) (LocalUser, error) {
	if u.IsSynced() {
		return LocalUser{}, errAccountsSynced
	}
	if role != "" && !validRole(role) {
		return LocalUser{}, errors.New("role must be admin or readonly")
	}
	newHash, err := hashNewPassword(newPassword)
	if err != nil {
		return LocalUser{}, err
	}

	u.mu.Lock()
	defer u.mu.Unlock()
	if u.synced {
		return LocalUser{}, errAccountsSynced
	}
	idx := u.indexOfIDLocked(id)
	if idx < 0 {
		return LocalUser{}, errUserNotFound
	}
	prev := u.users[idx]
	next := prev
	if role != "" && role != prev.Role {
		if prev.Role == roleAdmin && role == roleReadonly && u.adminCountLocked()+cliAdminCount <= 1 {
			return LocalUser{}, errLastAdmin
		}
		next.Role = role
	}
	if newHash != "" {
		next.PasswordHash = newHash
	}
	next.UpdatedAt = time.Now().Unix()
	prevVer := u.accountsVersion
	u.accountsVersion++
	u.users[idx] = next
	if err := u.saveLocked(); err != nil {
		u.users[idx] = prev
		u.accountsVersion = prevVer
		return LocalUser{}, err
	}
	return next, nil
}

func (u *UserStore) UpdatePasswordByName(username, currentPassword, newPassword string) (string, error) {
	if u.IsSynced() {
		return "", errAccountsSynced
	}
	if err := validPassword(newPassword); err != nil {
		return "", err
	}
	usr, ok := u.Get(username)
	if !ok {
		verifyPassword(currentPassword, dummyPBKDF2Hash)
		return "", errUserNotFound
	}
	if !verifyPassword(currentPassword, usr.PasswordHash) {
		return "", errWrongCurrentPassword
	}
	newHash, err := hashPassword(newPassword)
	if err != nil {
		return "", err
	}

	u.mu.Lock()
	defer u.mu.Unlock()
	if u.synced {
		return "", errAccountsSynced
	}
	idx := u.indexOfNameLocked(username)
	if idx < 0 {
		return "", errUserNotFound
	}
	if u.users[idx].PasswordHash != usr.PasswordHash {
		return "", errWrongCurrentPassword
	}
	prev := u.users[idx]
	prevVer := u.accountsVersion
	u.accountsVersion++
	u.users[idx].PasswordHash = newHash
	u.users[idx].UpdatedAt = time.Now().Unix()
	if err := u.saveLocked(); err != nil {
		u.users[idx] = prev
		u.accountsVersion = prevVer
		return "", err
	}
	return newHash, nil
}

func (u *UserStore) Delete(id int64, actingUser string, cliAdminCount int) (LocalUser, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.synced {
		return LocalUser{}, errAccountsSynced
	}
	idx := u.indexOfIDLocked(id)
	if idx < 0 {
		return LocalUser{}, errUserNotFound
	}
	target := u.users[idx]
	if actingUser != "" && target.Username == actingUser {
		return LocalUser{}, errCannotDeleteSelf
	}
	if target.Role == roleAdmin && u.adminCountLocked()+cliAdminCount <= 1 {
		return LocalUser{}, errLastAdmin
	}
	prev := make([]LocalUser, len(u.users))
	copy(prev, u.users)
	prevVer := u.accountsVersion
	u.accountsVersion++
	u.users = append(u.users[:idx], u.users[idx+1:]...)
	if err := u.saveLocked(); err != nil {
		u.users = prev
		u.accountsVersion = prevVer
		return LocalUser{}, err
	}
	return target, nil
}

type apiUserItem struct {
	ID        int64  `json:"id"`
	Username  string `json:"username"`
	Role      string `json:"role"`
	Source    string `json:"source"`
	CreatedAt int64  `json:"created_at,omitempty"`
	UpdatedAt int64  `json:"updated_at,omitempty"`
}

func (a *webApp) registerUsers(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/users", a.adminGuard(a.handleListUsers))
	mux.HandleFunc("POST /api/users", a.adminWrite(a.handleCreateUser))
	mux.HandleFunc("PUT /api/users/{id}", a.adminWrite(a.handleUpdateUser))
	mux.HandleFunc("DELETE /api/users/{id}", a.adminWrite(a.handleDeleteUser))
	mux.HandleFunc("POST /api/me/password", a.guard(a.handleChangeMyPassword))
}

// loopbackRemote reports whether the request really came from this
// machine. The Host header alone does not say that: a remote caller can
// send "Host: 127.0.0.1" (and a matching Origin) to a fogping with no
// login yet, which is exactly the first-admin bootstrap moment.
func loopbackRemote(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

// accountsManagedOnLeader is the follower's answer to every account
// change: the leader's table is the only one that is written, and this
// host's copy is replaced whole at the next sync.
func (a *webApp) accountsManagedOnLeader(w http.ResponseWriter) bool {
	c := a.cfg.cluster()
	if c == nil || c.Role != roleFollower {
		return false
	}
	jsonErr(w, http.StatusForbidden,
		"accounts are managed on the cluster leader ("+c.file.Leader+"); sign in there to change them")
	return true
}

func (a *webApp) adminGuard(h http.HandlerFunc) http.HandlerFunc {
	return a.guard(func(w http.ResponseWriter, r *http.Request) {
		if !a.authRequired() && !loopbackRemote(r) {
			jsonErr(w, http.StatusForbidden, "the first admin account can only be created from this machine (localhost)")
			return
		}
		sess, ok := a.sessionOf(r)
		if !ok {
			jsonErr(w, http.StatusUnauthorized, "sign in first")
			return
		}
		if sess.role != roleAdmin {
			jsonErr(w, http.StatusForbidden, "admin account required")
			return
		}
		h(w, r)
	})
}

// adminWrite gates account mutations. An admin session is enough: there
// is no separate editing switch to restart with. When no accounts exist
// yet, creating the first admin is allowed only from this machine — a
// loopback RemoteAddr and a local Host, not the Host header alone. On a
// cluster follower every account change is refused: the leader's table
// is authoritative and this host's copy is read-only.
func (a *webApp) adminWrite(h func(w http.ResponseWriter, r *http.Request, id int64)) http.HandlerFunc {
	return a.guard(func(w http.ResponseWriter, r *http.Request) {
		if !sameOrigin(r) {
			jsonErr(w, http.StatusForbidden, "cross-origin request refused")
			return
		}
		if a.accountsManagedOnLeader(w) {
			return
		}
		if !a.authRequired() && (!a.hostOK(r.Host) || !loopbackRemote(r)) {
			jsonErr(w, http.StatusForbidden, "the first admin account can only be created from this machine (localhost)")
			return
		}
		sess, ok := a.sessionOf(r)
		if !ok {
			jsonErr(w, http.StatusUnauthorized, "sign in first")
			return
		}
		if sess.role != roleAdmin {
			jsonErr(w, http.StatusForbidden, "admin account required")
			return
		}
		id, ok := pathID(w, r)
		if !ok {
			return
		}
		h(w, r, id)
	})
}

func (a *webApp) handleListUsers(w http.ResponseWriter, r *http.Request) {
	var out []apiUserItem
	cliNames := make([]string, 0, len(a.users))
	for name := range a.users {
		cliNames = append(cliNames, name)
	}
	sort.Strings(cliNames)
	for _, name := range cliNames {
		out = append(out, apiUserItem{
			ID:       0,
			Username: name,
			Role:     roleAdmin,
			Source:   userSourceCLI,
		})
	}
	source := userSourceLocal
	if a.userStore.IsSynced() {
		source = userSourceSynced
	}
	for _, u := range a.userStore.List() {
		out = append(out, apiUserItem{
			ID:        u.ID,
			Username:  u.Username,
			Role:      u.Role,
			Source:    source,
			CreatedAt: u.CreatedAt,
			UpdatedAt: u.UpdatedAt,
		})
	}
	if out == nil {
		out = []apiUserItem{}
	}
	resp := map[string]any{
		"users":            out,
		"synced":           a.userStore.IsSynced(),
		"accounts_version": a.userStore.AccountsVersion(),
	}
	if c := a.cfg.cluster(); c != nil && c.Role == roleFollower {
		resp["managed_on_leader"] = true
		resp["leader"] = c.file.Leader
	}
	writeJSON(w, resp)
}

func decodeStrictJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
		jsonErr(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json")
		return false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			jsonErr(w, http.StatusRequestEntityTooLarge, "request body is too large")
			return false
		}
		jsonErr(w, http.StatusBadRequest, "bad JSON: "+err.Error())
		return false
	}
	return true
}

// readonlyAllowed: admin accounts are free and unlimited; the read-only
// role comes with registration. Existing read-only accounts keep their
// data while unregistered, but cannot sign in until registration returns.
func (a *webApp) readonlyAllowed() bool { return a.cfg.Reg.active(time.Now()) }

const readonlyLockedMsg = "the read-only role comes with registration; to request a key, email route66traffic66@gmail.com"

func (a *webApp) handleCreateUser(w http.ResponseWriter, r *http.Request, _ int64) {
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Role     string `json:"role"`
	}
	if !decodeStrictJSON(w, r, &body) {
		return
	}
	if body.Role == "" {
		body.Role = roleAdmin
	}
	if body.Role == roleReadonly && !a.readonlyAllowed() {
		jsonErr(w, http.StatusForbidden, readonlyLockedMsg)
		return
	}
	u, err := a.userStore.Create(body.Username, body.Password, body.Role, a.users)
	if err != nil {
		switch {
		case errors.Is(err, errAccountsSynced):
			jsonErr(w, http.StatusForbidden, err.Error())
		case errors.Is(err, errUserExists):
			jsonErr(w, http.StatusConflict, err.Error())
		case errors.Is(err, errFirstUserMustBeAdmin):
			jsonErr(w, http.StatusBadRequest, err.Error())
		default:
			if strings.Contains(err.Error(), "username") || strings.Contains(err.Error(), "password") || strings.Contains(err.Error(), "role") {
				jsonErr(w, http.StatusBadRequest, err.Error())
			} else {
				jsonErr(w, http.StatusInternalServerError, err.Error())
			}
		}
		return
	}
	w.WriteHeader(http.StatusCreated)
	writeJSON(w, apiUserItem{
		ID:        u.ID,
		Username:  u.Username,
		Role:      u.Role,
		Source:    userSourceLocal,
		CreatedAt: u.CreatedAt,
		UpdatedAt: u.UpdatedAt,
	})
}

func (a *webApp) handleUpdateUser(w http.ResponseWriter, r *http.Request, id int64) {
	var body struct {
		Role     string `json:"role"`
		Password string `json:"password"`
	}
	if !decodeStrictJSON(w, r, &body) {
		return
	}
	if body.Role == "" && body.Password == "" {
		jsonErr(w, http.StatusBadRequest, "provide role and/or password")
		return
	}
	if body.Role == roleReadonly && !a.readonlyAllowed() {
		if cur, ok := a.userStore.GetByID(id); !ok || cur.Role != roleReadonly {
			jsonErr(w, http.StatusForbidden, readonlyLockedMsg)
			return
		}
	}
	u, err := a.userStore.Update(id, body.Role, body.Password, len(a.users))
	if err != nil {
		switch {
		case errors.Is(err, errAccountsSynced):
			jsonErr(w, http.StatusForbidden, err.Error())
		case errors.Is(err, errUserNotFound):
			jsonErr(w, http.StatusNotFound, err.Error())
		case errors.Is(err, errLastAdmin):
			jsonErr(w, http.StatusConflict, err.Error())
		default:
			if strings.Contains(err.Error(), "password") || strings.Contains(err.Error(), "role") {
				jsonErr(w, http.StatusBadRequest, err.Error())
			} else {
				jsonErr(w, http.StatusInternalServerError, err.Error())
			}
		}
		return
	}
	if body.Password != "" {
		a.sess.revokeUser(u.Username)
	}
	writeJSON(w, apiUserItem{
		ID:        u.ID,
		Username:  u.Username,
		Role:      u.Role,
		Source:    userSourceLocal,
		CreatedAt: u.CreatedAt,
		UpdatedAt: u.UpdatedAt,
	})
}

func (a *webApp) handleDeleteUser(w http.ResponseWriter, r *http.Request, id int64) {
	sess, _ := a.sessionOf(r)
	deleted, err := a.userStore.Delete(id, sess.user, len(a.users))
	if err != nil {
		switch {
		case errors.Is(err, errAccountsSynced):
			jsonErr(w, http.StatusForbidden, err.Error())
		case errors.Is(err, errUserNotFound):
			jsonErr(w, http.StatusNotFound, err.Error())
		case errors.Is(err, errCannotDeleteSelf):
			jsonErr(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, errLastAdmin):
			jsonErr(w, http.StatusConflict, err.Error())
		default:
			jsonErr(w, http.StatusInternalServerError, err.Error())
		}
		return
	}
	a.sess.revokeUser(deleted.Username)
	writeJSON(w, map[string]bool{"ok": true})
}

func (a *webApp) handleChangeMyPassword(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		jsonErr(w, http.StatusForbidden, "cross-origin request refused")
		return
	}
	sess, ok := a.sessionOf(r)
	if !ok || sess.user == "" {
		jsonErr(w, http.StatusUnauthorized, "sign in first")
		return
	}
	if sess.source != userSourceLocal && sess.source != userSourceSynced {
		jsonErr(w, http.StatusConflict, "CLI account passwords are changed via startup arguments or passwd-file")
		return
	}
	if a.accountsManagedOnLeader(w) {
		return
	}
	var body struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	if !decodeStrictJSON(w, r, &body) {
		return
	}
	newHash, err := a.userStore.UpdatePasswordByName(sess.user, body.CurrentPassword, body.NewPassword)
	if err != nil {
		switch {
		case errors.Is(err, errAccountsSynced):
			jsonErr(w, http.StatusForbidden, err.Error())
		case errors.Is(err, errWrongCurrentPassword):
			jsonErr(w, http.StatusUnauthorized, err.Error())
		case errors.Is(err, errUserNotFound):
			jsonErr(w, http.StatusNotFound, err.Error())
		default:
			if strings.Contains(err.Error(), "password") {
				jsonErr(w, http.StatusBadRequest, err.Error())
			} else {
				jsonErr(w, http.StatusInternalServerError, err.Error())
			}
		}
		return
	}
	var keepTok string
	if c, err := r.Cookie("fogping_session"); err == nil {
		keepTok = c.Value
	}
	a.sess.revokeUserExcept(sess.user, keepTok)
	a.sess.updatePwHash(keepTok, newHash)
	writeJSON(w, map[string]bool{"ok": true})
}
