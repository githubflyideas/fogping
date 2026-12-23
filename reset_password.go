package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

// ResetPasswordByName sets a web account's password without the current
// one. It backs the offline `fogping reset-password USERNAME` command:
// the person running it already has write access to data/users.json, so
// possession of the file is the credential. A synced (follower) table is
// refused — the leader's copy would overwrite the change on next sync.
func (u *UserStore) ResetPasswordByName(username, newPassword string) error {
	if u.IsSynced() {
		return errAccountsSynced
	}
	if err := validPassword(newPassword); err != nil {
		return err
	}
	newHash, err := hashPassword(newPassword)
	if err != nil {
		return err
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.synced {
		return errAccountsSynced
	}
	idx := u.indexOfNameLocked(username)
	if idx < 0 {
		return errUserNotFound
	}
	prev := u.users[idx]
	prevVer := u.accountsVersion
	u.accountsVersion++
	u.users[idx].PasswordHash = newHash
	u.users[idx].UpdatedAt = time.Now().Unix()
	if err := u.saveLocked(); err != nil {
		u.users[idx] = prev
		u.accountsVersion = prevVer
		return err
	}
	return nil
}

// resetPasswordCmd is `fogping reset-password USERNAME`. fogping must be
// stopped: a running server holds the account table in memory and would
// not see the change (and could overwrite it). The new password is read
// from stdin — typed without echo on a terminal, or one line when piped.
func resetPasswordCmd(dir, username string, in io.Reader, prompt io.Writer) error {
	path := filepath.Join(dir, "users.json")
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("no web accounts yet (%s does not exist); run from the install directory, or create the first admin from this machine under Settings → Accounts", path)
		}
		return err
	}
	us, err := openUserStore(path)
	if err != nil {
		return err
	}
	if us.IsSynced() {
		return errAccountsSynced
	}
	if _, ok := us.Get(username); !ok {
		return fmt.Errorf("account %q not found in %s", username, path)
	}
	pw, err := readNewPassword(in, prompt, username)
	if err != nil {
		return err
	}
	if err := us.ResetPasswordByName(username, pw); err != nil {
		return err
	}
	fmt.Fprintf(prompt, "password for %q reset in %s; start fogping again and sign in with the new password\n", username, path)
	return nil
}

// readNewPassword prompts on a terminal (no echo, typed twice) and reads
// a single line when stdin is a pipe.
func readNewPassword(in io.Reader, prompt io.Writer, username string) (string, error) {
	f, isFile := in.(*os.File)
	tty := false
	if isFile {
		if st, err := f.Stat(); err == nil && st.Mode()&os.ModeCharDevice != 0 {
			tty = true
		}
	}
	if !tty {
		line, err := bufio.NewReader(in).ReadString('\n')
		if err != nil && line == "" {
			return "", fmt.Errorf("read new password: %w", err)
		}
		return strings.TrimRight(line, "\r\n"), nil
	}
	fmt.Fprintf(prompt, "New password for %q: ", username)
	pw, err := readLineNoEcho(f)
	fmt.Fprintln(prompt)
	if err != nil {
		return "", err
	}
	fmt.Fprint(prompt, "Type it again: ")
	again, err := readLineNoEcho(f)
	fmt.Fprintln(prompt)
	if err != nil {
		return "", err
	}
	if pw != again {
		return "", errors.New("the two passwords do not match; nothing was changed")
	}
	return pw, nil
}

// readLineNoEcho reads one line with terminal echo turned off. If the
// ioctl is refused it falls back to a plain read rather than failing.
func readLineNoEcho(f *os.File) (string, error) {
	fd := f.Fd()
	var old syscall.Termios
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, uintptr(syscall.TCGETS), uintptr(unsafe.Pointer(&old))); errno == 0 {
		quiet := old
		quiet.Lflag &^= syscall.ECHO
		syscall.Syscall(syscall.SYS_IOCTL, fd, uintptr(syscall.TCSETS), uintptr(unsafe.Pointer(&quiet)))
		defer syscall.Syscall(syscall.SYS_IOCTL, fd, uintptr(syscall.TCSETS), uintptr(unsafe.Pointer(&old)))
	}
	line, err := bufio.NewReader(f).ReadString('\n')
	if err != nil && line == "" {
		return "", fmt.Errorf("read password: %w", err)
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// resetPasswordMain handles `fogping reset-password USERNAME` before flag
// parsing; handled=false means normal start-up continues.
func resetPasswordMain(argv []string) (int, bool) {
	if len(argv) < 2 || argv[1] != "reset-password" {
		return 0, false
	}
	if len(argv) != 3 {
		fmt.Fprintln(os.Stderr, "fogping: usage: ./fogping reset-password USERNAME")
		return 2, true
	}
	if err := resetPasswordCmd(defaultConfig().DataDir, argv[2], os.Stdin, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "fogping: %v\n", err)
		return 1, true
	}
	return 0, true
}
