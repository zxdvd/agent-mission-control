//go:build linux || darwin

package preferences

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"strings"
	"syscall"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

// Open each component without following symlinks. An administrator-owned store
// also requires the entire path to stay outside the service account’s control.
func (s Store) directory(serving bool) (*os.File, error) {
	if serving && os.Geteuid() == 0 {
		return nil, errors.New("preferences require an unprivileged PMC runtime")
	}
	flags := unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	fd, err := unix.Open("/", flags, 0)
	if err != nil {
		return nil, err
	}
	parts := strings.Split(strings.TrimPrefix(s.dir, "/"), "/")
	adminPath := true
	for i, part := range parts {
		next, err := unix.Openat(fd, part, flags, 0)
		unix.Close(fd)
		if err != nil {
			return nil, err
		}
		fd = next
		if serving {
			var st unix.Stat_t
			if err := unix.Fstat(fd, &st); err != nil {
				unix.Close(fd)
				return nil, err
			}
			adminPath = adminPath && st.Uid == 0 && st.Mode&0022 == 0 && writeDenied(fd, ".")
			if i == len(parts)-1 && (st.Mode&0027 != 0 || (st.Uid != uint32(os.Geteuid()) && !adminPath)) {
				unix.Close(fd)
				return nil, errors.New("preferences require a private service-owned directory or a protected administrator-owned directory")
			}
		}
	}
	return os.NewFile(uintptr(fd), s.dir), nil
}

func writeDenied(fd int, name string) bool {
	err := unix.Faccessat(fd, name, unix.W_OK, unix.AT_EACCESS)
	return errors.Is(err, unix.EACCES) || errors.Is(err, unix.EROFS) || errors.Is(err, unix.EPERM)
}

func (s Store) read(dir *os.File, serving bool) (Snapshot, error) {
	fd, err := unix.Openat(int(dir.Fd()), s.name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if errors.Is(err, os.ErrNotExist) {
		return Snapshot{Revision: "new"}, nil
	}
	if err != nil {
		return Snapshot{}, err
	}
	f := os.NewFile(uintptr(fd), s.name)
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return Snapshot{}, err
	}
	stat := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || stat.Nlink != 1 || info.Mode().Perm()&0022 != 0 {
		return Snapshot{}, errors.New("unsafe preferences file")
	}
	if serving {
		parent, err := dir.Stat()
		if err != nil {
			return Snapshot{}, err
		}
		if stat.Uid != parent.Sys().(*syscall.Stat_t).Uid || info.Mode().Perm()&0007 != 0 || (stat.Uid == 0 && !writeDenied(int(dir.Fd()), s.name)) {
			return Snapshot{}, errors.New("unsafe preferences file")
		}
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxBytes+128))
	if err != nil {
		return Snapshot{}, err
	}
	first, body, ok := strings.Cut(string(data), "\n")
	rev := strings.TrimSuffix(strings.TrimPrefix(first, header), " -->")
	raw, err := hex.DecodeString(rev)
	if !ok || err != nil || len(raw) != 16 || first != header+rev+" -->" || !validText(body) {
		return Snapshot{}, errors.New("invalid preferences file")
	}
	return Snapshot{rev, body}, nil
}

func validText(text string) bool {
	return len(text) <= MaxBytes && utf8.ValidString(text) && !strings.ContainsRune(text, 0)
}

func (s Store) Read() (Snapshot, error) {
	d, err := s.directory(false)
	if err != nil {
		return Snapshot{}, err
	}
	defer d.Close()
	return s.read(d, false)
}

// ReadForReply rechecks the publication owner and permissions on each read.
func (s Store) ReadForReply() (Snapshot, error) {
	d, err := s.directory(true)
	if err != nil {
		return Snapshot{}, err
	}
	defer d.Close()
	return s.read(d, true)
}

func (s Store) Save(expected, text string) (Snapshot, error) {
	if !validText(text) {
		return Snapshot{}, errors.New("preferences must be valid UTF-8, up to 8192 bytes, without NUL")
	}
	d, err := s.directory(false)
	if err != nil {
		return Snapshot{}, err
	}
	defer d.Close()
	info, err := d.Stat()
	if err != nil {
		return Snapshot{}, err
	}
	if info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) || info.Mode().Perm()&0022 != 0 {
		return Snapshot{}, errors.New("only the owner of a protected preferences directory may publish")
	}
	dir := int(d.Fd())
	if err := unix.Flock(dir, unix.LOCK_EX); err != nil {
		return Snapshot{}, err
	}
	old, err := s.read(d, false)
	if err != nil {
		return Snapshot{}, err
	}
	if old.Revision != expected {
		return Snapshot{}, errors.New("preferences changed; show the current revision before editing")
	}
	if old.Text == text {
		return old, nil
	}
	var nonce [16]byte
	rand.Read(nonce[:])
	next := Snapshot{hex.EncodeToString(nonce[:]), text}
	temp := "." + next.Revision
	fd, err := unix.Openat(dir, temp, unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY|unix.O_CLOEXEC, 0600)
	if err != nil {
		return Snapshot{}, err
	}
	f := os.NewFile(uintptr(fd), temp)
	defer unix.Unlinkat(dir, temp, 0)
	// Only administrator publications need to grant the directory group access.
	if _, err = f.WriteString(header + next.Revision + " -->\n" + text); err == nil && os.Geteuid() == 0 {
		err = f.Chown(-1, int(info.Sys().(*syscall.Stat_t).Gid))
	}
	if err == nil {
		err = f.Chmod(0640)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return Snapshot{}, err
	}
	if closeErr != nil {
		return Snapshot{}, closeErr
	}
	if err := unix.Renameat(dir, temp, dir, s.name); err != nil {
		return Snapshot{}, err
	}
	return next, d.Sync()
}
