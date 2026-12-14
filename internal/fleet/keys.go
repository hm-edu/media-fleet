package fleet

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"sync"

	"charm.land/huh/v2"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/term"
)

func interactive() bool {
	return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
}

var promptMu sync.Mutex

// askSecret asks for something that must not be shown or end up in a shell
// history.
func askSecret(what string) (string, error) {
	if !interactive() {
		return "", fmt.Errorf("no terminal to ask for the %s", what)
	}
	promptMu.Lock()
	defer promptMu.Unlock()
	var v string
	err := huh.NewInput().Title(what).EchoMode(huh.EchoModePassword).Value(&v).Run()
	return v, err
}

func askConfirm(question string) bool {
	if !interactive() {
		return false
	}
	promptMu.Lock()
	defer promptMu.Unlock()
	var yes bool
	if err := huh.NewConfirm().Title(question).Value(&yes).Run(); err != nil {
		return false
	}
	return yes
}

// lockedBuffer collects output that arrives from two streams at once.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// rawTerminal hands every key press to the remote shell.
func rawTerminal() (restore func(), err error) {
	fd := int(os.Stdin.Fd())
	state, err := term.MakeRaw(fd)
	if err != nil {
		return nil, err
	}
	undo := enableVT()
	var once sync.Once
	return func() {
		once.Do(func() {
			undo()
			term.Restore(fd, state)
		})
	}, nil
}

// ------------------------------------------------------ your key ----

// signers offers your key to a server that asks for one. The key is loaded
// (and its passphrase asked for) once, on first use.
func (a *app) signers() ([]ssh.Signer, error) {
	a.keyOnce.Do(func() { a.keySigner, a.keyErr = loadSigner(a.cfg.SSHKey) })
	if a.keyErr != nil {
		return nil, a.keyErr
	}
	return []ssh.Signer{a.keySigner}, nil
}

func loadSigner(path string) (ssh.Signer, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("your key %s does not exist (fleet key creates one)", path)
	}
	if err != nil {
		return nil, err
	}
	signer, err := ssh.ParsePrivateKey(data)
	var locked *ssh.PassphraseMissingError
	if !errors.As(err, &locked) {
		if err != nil {
			return nil, fmt.Errorf("%s: %v", path, err)
		}
		return signer, nil
	}
	if s := agentSigner(path, locked.PublicKey); s != nil {
		return s, nil
	}
	pass, err := askSecret("passphrase of " + path)
	if err != nil {
		return nil, fmt.Errorf("%s has a passphrase: %v (or load it into ssh-agent: ssh-add %s)", path, err, path)
	}
	signer, err = ssh.ParsePrivateKeyWithPassphrase(data, []byte(pass))
	if err != nil {
		return nil, fmt.Errorf("%s: %v", path, err)
	}
	return signer, nil
}

// agentSigner finds a passphrase-protected key in a running ssh-agent.
func agentSigner(path string, pub ssh.PublicKey) ssh.Signer {
	if pub == nil {
		if line, err := os.ReadFile(path + ".pub"); err == nil {
			pub, _, _, _, _ = ssh.ParseAuthorizedKey(line)
		}
	}
	sock := os.Getenv("SSH_AUTH_SOCK")
	if pub == nil || sock == "" {
		return nil
	}
	conn, err := net.Dial("unix", sock)
	if err != nil {
		return nil
	}
	signers, err := agent.NewClient(conn).Signers()
	if err != nil {
		conn.Close()
		return nil
	}
	for _, s := range signers {
		if bytes.Equal(s.PublicKey().Marshal(), pub.Marshal()) {
			return s // the connection stays open for signing
		}
	}
	conn.Close()
	return nil
}

// publicKeyLine returns the authorized_keys line of your key without needing
// its passphrase.
func publicKeyLine(path string) (string, error) {
	if line, err := os.ReadFile(path + ".pub"); err == nil {
		if _, _, _, _, err := ssh.ParseAuthorizedKey(line); err == nil {
			return strings.TrimSpace(string(line)), nil
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	var pub ssh.PublicKey
	signer, err := ssh.ParsePrivateKey(data)
	var locked *ssh.PassphraseMissingError
	switch {
	case err == nil:
		pub = signer.PublicKey()
	case errors.As(err, &locked) && locked.PublicKey != nil:
		pub = locked.PublicKey
	default:
		return "", fmt.Errorf("%s: %v", path, err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub))), nil
}

// keyListed reports whether a public key line is among the site's keys.
func (a *app) keyListed(line string) bool {
	f := strings.Fields(line)
	if len(f) < 2 {
		return false
	}
	keys, _ := a.authorizedKeys()
	for _, l := range strings.Split(string(keys), "\n") {
		if k := strings.Fields(l); len(k) >= 2 && k[1] == f[1] {
			return true
		}
	}
	return false
}

func createKey(path string) error {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	comment := "fleet"
	if u, err := user.Current(); err == nil {
		name := u.Username[strings.LastIndexAny(u.Username, `\/`)+1:]
		if host, err := os.Hostname(); err == nil {
			comment = name + "@" + host
		}
	}
	block, err := ssh.MarshalPrivateKey(priv, comment)
	if err != nil {
		return err
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err = f.Write(pem.EncodeToMemory(block)); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey()))) + " " + comment + "\n"
	return os.WriteFile(path+".pub", []byte(line), 0o644)
}

// cmdKey shows your public key, the line the maintainer of the site needs,
// and offers to create a key if there is none.
func (a *app) cmdKey(create bool) error {
	path := a.cfg.SSHKey
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		if !create && !askConfirm(fmt.Sprintf("You have no SSH key yet (%s). Create one now?", path)) {
			return fmt.Errorf("no key at %s. Create one with: fleet key --create", path)
		}
		if err := createKey(path); err != nil {
			return err
		}
		say("created %s (keep this file to yourself) and %s.pub", path, path)
		say("")
	}
	line, err := publicKeyLine(path)
	if err != nil {
		return err
	}
	if a.keyListed(line) {
		say("Your key is in %s:", rel(a.path(keysFile)))
		say("")
		say("%s", line)
		say("")
		say("If a router does not accept it yet, the site's maintainer has to run: fleet harden all")
		return nil
	}
	say("Your public key. Send this one line to whoever maintains the site; it goes into")
	say("%s and reaches the routers with: fleet harden all", rel(a.path(keysFile)))
	say("")
	say("%s", line)
	return nil
}
