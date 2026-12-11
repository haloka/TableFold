package driver

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// SSHTunnel holds a live SSH bastion client with automatic reconnect and dials target database endpoints
// in-memory without binding any local TCP port.
type SSHTunnel struct {
	cfg     SSHTunnelConfig
	secrets Secrets
	mu      sync.Mutex
	client  *ssh.Client
	closed  bool
}

// OpenSSHTunnel establishes an SSH connection to the configured bastion host.
func OpenSSHTunnel(cfg SSHTunnelConfig, secrets Secrets) (*SSHTunnel, error) {
	if !cfg.Enabled {
		return nil, nil
	}
	if cfg.Host == "" || cfg.User == "" {
		return nil, fmt.Errorf("SSH tunnel requires host and user")
	}
	t := &SSHTunnel{cfg: cfg, secrets: secrets}
	client, err := t.dialClient()
	if err != nil {
		return nil, err
	}
	t.client = client
	return t, nil
}

func (t *SSHTunnel) dialClient() (*ssh.Client, error) {
	port := t.cfg.Port
	if port <= 0 {
		port = 22
	}

	var authMethods []ssh.AuthMethod
	if t.cfg.AuthMethod == "password" || (t.cfg.PrivateKeyPath == "" && t.secrets.SSHPassword != "") {
		authMethods = append(authMethods, ssh.Password(t.secrets.SSHPassword))
	}
	if t.cfg.PrivateKeyPath != "" {
		keyPath := t.cfg.PrivateKeyPath
		if strings.HasPrefix(keyPath, "~/") {
			if home, err := os.UserHomeDir(); err == nil {
				keyPath = filepath.Join(home, keyPath[2:])
			}
		}
		rawKey, err := os.ReadFile(keyPath)
		if err != nil {
			return nil, fmt.Errorf("read SSH private key %q: %w", keyPath, err)
		}
		var signer ssh.Signer
		if t.secrets.SSHPassphrase != "" {
			signer, err = ssh.ParsePrivateKeyWithPassphrase(rawKey, []byte(t.secrets.SSHPassphrase))
		} else {
			signer, err = ssh.ParsePrivateKey(rawKey)
		}
		if err != nil {
			return nil, fmt.Errorf("parse SSH private key: %w", err)
		}
		authMethods = append(authMethods, ssh.PublicKeys(signer))
	}
	if len(authMethods) == 0 {
		return nil, fmt.Errorf("SSH tunnel requires a private key or password")
	}

	sshCfg := &ssh.ClientConfig{
		User:            t.cfg.User,
		Auth:            authMethods,
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         15 * time.Second,
	}
	addr := net.JoinHostPort(t.cfg.Host, fmt.Sprintf("%d", port))
	client, err := ssh.Dial("tcp", addr, sshCfg)
	if err != nil {
		return nil, fmt.Errorf("dial SSH bastion %s: %w", addr, err)
	}
	return client, nil
}

func (t *SSHTunnel) getClient(forceReconnect bool) (*ssh.Client, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return nil, fmt.Errorf("ssh tunnel is closed")
	}
	if !forceReconnect && t.client != nil {
		return t.client, nil
	}
	if t.client != nil {
		_ = t.client.Close()
		t.client = nil
	}
	client, err := t.dialClient()
	if err != nil {
		return nil, err
	}
	t.client = client
	return client, nil
}

// DialContext opens a forwarded TCP stream over the SSH client, reconnecting once if the tunnel dropped,
// and closing late connections if ctx expires first to prevent SSH channel leaks.
func (t *SSHTunnel) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	if t == nil {
		return nil, fmt.Errorf("ssh tunnel is closed")
	}
	client, err := t.getClient(false)
	if err != nil {
		return nil, err
	}

	conn, err := dialWithCancel(ctx, client, network, addr)
	if err == nil || ctx.Err() != nil {
		return conn, err
	}

	// Reconnect SSH bastion once on dropped/idle tunnel and retry Dial.
	freshClient, rerr := t.getClient(true)
	if rerr != nil {
		return nil, err
	}
	return dialWithCancel(ctx, freshClient, network, addr)
}

func dialWithCancel(ctx context.Context, client *ssh.Client, network, addr string) (net.Conn, error) {
	type dialRes struct {
		conn net.Conn
		err  error
	}
	ch := make(chan dialRes, 1)
	go func() {
		c, err := client.Dial(network, addr)
		select {
		case ch <- dialRes{conn: c, err: err}:
		default:
			if c != nil {
				_ = c.Close()
			}
		}
	}()
	select {
	case <-ctx.Done():
		// Drain asynchronously if Dial completes right at cancellation so the channel cannot leak.
		select {
		case r := <-ch:
			if r.conn != nil {
				_ = r.conn.Close()
			}
		default:
		}
		return nil, ctx.Err()
	case r := <-ch:
		return r.conn, r.err
	}
}

// Close closes the underlying SSH client.
func (t *SSHTunnel) Close() error {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	t.closed = true
	c := t.client
	t.client = nil
	t.mu.Unlock()
	if c == nil {
		return nil
	}
	return c.Close()
}
