package sandbox

import (
	"bytes"
	"context"
	"crypto/des"
	"errors"
	"io"
	"math/bits"
	"net"
	"time"

	"github.com/jiwei-dot/yumibot/internal/contract"
)

// Runtime adapts the Docker manager to the browser server. Files are available
// before the first turn and while the desktop is asleep.
type Runtime struct{ *Manager }

func (r Runtime) WorkspaceDir(user string) (string, error) {
	if err := r.prepareDirs(user); err != nil {
		return "", err
	}
	return r.Manager.WorkspaceDir(user), nil
}

func (r Runtime) AcquireDesktop(ctx context.Context, user string) (contract.DesktopClient, func(), error) {
	return r.Manager.AcquireDesktop(ctx, user)
}

func (r Runtime) AcquireVNC(ctx context.Context, user string) (net.Conn, func(), error) {
	addr, password, release, err := r.Manager.AcquireVNC(ctx, user)
	if err != nil {
		return nil, nil, err
	}
	dialer := net.Dialer{Timeout: 5 * time.Second}
	remote, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		release()
		return nil, nil, err
	}
	if err := authenticateVNC(remote, password); err != nil {
		remote.Close()
		release()
		return nil, nil, err
	}
	client, proxy := net.Pipe()
	go bridgeVNC(proxy, remote)
	return client, release, nil
}

const rfbVersion = "RFB 003.008\n"

var errVNC = errors.New("VNC handshake failed")

func expect(conn net.Conn, want string) error {
	data := make([]byte, len(want))
	if _, err := io.ReadFull(conn, data); err != nil || string(data) != want {
		return errVNC
	}
	return nil
}

// Xtigervnc uses RFB 3.8 security type 2. Only the host handles its challenge
// and per-desktop password. Never forward either to a browser.
func authenticateVNC(conn net.Conn, password string) error {
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return err
	}
	if expect(conn, rfbVersion) != nil {
		return errVNC
	}
	if _, err := io.WriteString(conn, rfbVersion); err != nil {
		return err
	}
	var count [1]byte
	if _, err := io.ReadFull(conn, count[:]); err != nil {
		return err
	}
	types := make([]byte, count[0])
	if _, err := io.ReadFull(conn, types); err != nil || !bytes.Contains(types, []byte{2}) {
		return errVNC
	}
	if _, err := conn.Write([]byte{2}); err != nil {
		return err
	}
	var challenge [16]byte
	if _, err := io.ReadFull(conn, challenge[:]); err != nil {
		return err
	}
	var key [8]byte
	copy(key[:], password)
	for i := range key {
		key[i] = bits.Reverse8(key[i])
	}
	cipher, err := des.NewCipher(key[:])
	if err != nil {
		return err
	}
	cipher.Encrypt(challenge[:8], challenge[:8])
	cipher.Encrypt(challenge[8:], challenge[8:])
	if _, err := conn.Write(challenge[:]); err != nil {
		return err
	}
	if expect(conn, "\x00\x00\x00\x00") != nil {
		return errVNC
	}
	return conn.SetDeadline(time.Time{})
}

// The WebSocket is already session-authenticated. Negotiate its local RFB
// connection, then pass ClientInit and subsequent bytes through unchanged.
func bridgeVNC(local, remote net.Conn) {
	defer local.Close()
	defer remote.Close()
	local.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(local, rfbVersion); err != nil || expect(local, rfbVersion) != nil {
		return
	}
	if _, err := local.Write([]byte{1, 1}); err != nil || expect(local, "\x01") != nil {
		return
	}
	if _, err := local.Write([]byte{0, 0, 0, 0}); err != nil {
		return
	}
	local.SetDeadline(time.Time{})
	go func() {
		io.Copy(remote, local)
		remote.Close()
	}()
	io.Copy(local, remote)
}
