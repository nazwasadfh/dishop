package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
)

// The keyring is exported through the freedesktop Secret Service API, which
// GNOME Keyring, KWallet 6 and KeePassXC all offer. Copying the keyring files
// is not enough: they are encrypted with the old login password, so on a new
// system with another password they stay locked and browsers lose their saved
// logins. dishop reads the decrypted secrets instead, stores them in the
// (encrypted) .hop and adds them to the keyring of the new system.

const (
	ssName       = "org.freedesktop.secrets"
	ssPath       = dbus.ObjectPath("/org/freedesktop/secrets")
	ssService    = "org.freedesktop.Secret.Service"
	ssCollection = "org.freedesktop.Secret.Collection"
	ssItem       = "org.freedesktop.Secret.Item"
	ssPrompt     = "org.freedesktop.Secret.Prompt"
	keyringTar   = "keyring.json"
	// promptTimeout bounds how long dishop waits for an unlock dialog.
	promptTimeout = 3 * time.Minute
)

// keyringFileRules match the encrypted keyring files that the export replaces.
var keyringFileRules = newRules([]string{".local/share/keyrings/*.keyring"})

// KeyringDump is the decrypted content of the keyring. It is stored as its own
// archive entry, never in the manifest, so "dishop info" cannot print it.
type KeyringDump struct {
	Collections []KeyringCollection `json:"collections"`
}

type KeyringCollection struct {
	Label   string        `json:"label"`
	Default bool          `json:"default,omitempty"`
	Items   []KeyringItem `json:"items"`
}

type KeyringItem struct {
	Label       string            `json:"label"`
	Attributes  map[string]string `json:"attributes"`
	Secret      []byte            `json:"secret"`
	ContentType string            `json:"content_type,omitempty"`
}

// KeyringInfo is the part of the dump that the manifest shows.
type KeyringInfo struct {
	Collections []string `json:"collections"`
	Items       int      `json:"items"`
}

func (d *KeyringDump) info() *KeyringInfo {
	ki := &KeyringInfo{}
	for _, c := range d.Collections {
		ki.Collections = append(ki.Collections, c.Label)
		ki.Items += len(c.Items)
	}
	return ki
}

// ssSecret is the Secret struct of the API: (oayays).
type ssSecret struct {
	Session     dbus.ObjectPath
	Parameters  []byte
	Value       []byte
	ContentType string
}

type secretService struct {
	conn    *dbus.Conn
	svc     dbus.BusObject
	session dbus.ObjectPath
}

// errNoSecretService means no keyring daemon runs or can be started.
var errNoSecretService = errors.New("no Secret Service (GNOME Keyring, KWallet, KeePassXC) is running")

// connectBus opens a private session bus connection, so closing it does not
// affect other users of the shared one.
func connectBus() (*dbus.Conn, error) {
	conn, err := dbus.SessionBusPrivate()
	if err != nil {
		return nil, err
	}
	if err := conn.Auth(nil); err != nil {
		conn.Close()
		return nil, err
	}
	if err := conn.Hello(); err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

func openSecretService() (*secretService, error) {
	conn, err := connectBus()
	if err != nil {
		return nil, errNoSecretService
	}
	if !nameAvailable(conn, ssName) {
		conn.Close()
		return nil, errNoSecretService
	}
	s := &secretService{conn: conn, svc: conn.Object(ssName, ssPath)}
	var out dbus.Variant
	// "plain" sends secrets unencrypted over the private session bus, as
	// secret-tool does. They never leave this machine unencrypted.
	if err := s.svc.Call(ssService+".OpenSession", 0, "plain", dbus.MakeVariant("")).Store(&out, &s.session); err != nil {
		conn.Close()
		return nil, fmt.Errorf("opening a keyring session: %w", err)
	}
	return s, nil
}

func (s *secretService) Close() {
	if s.session != "" {
		s.conn.Object(ssName, s.session).Call("org.freedesktop.Secret.Session.Close", 0)
	}
	s.conn.Close()
}

// secretServiceAvailable reports whether a keyring service runs or can be started.
func secretServiceAvailable() bool {
	conn, err := connectBus()
	if err != nil {
		return false
	}
	defer conn.Close()
	return nameAvailable(conn, ssName)
}

func nameAvailable(conn *dbus.Conn, name string) bool {
	for _, method := range []string{"ListNames", "ListActivatableNames"} {
		var names []string
		if conn.BusObject().Call("org.freedesktop.DBus."+method, 0).Store(&names) == nil && slices.Contains(names, name) {
			return true
		}
	}
	return false
}

func (s *secretService) prop(path dbus.ObjectPath, iface, name string) (dbus.Variant, error) {
	return s.conn.Object(ssName, path).GetProperty(iface + "." + name)
}

// prompt runs an unlock or create dialog and returns its result.
func (s *secretService) prompt(p dbus.ObjectPath) (dbus.Variant, error) {
	if p == "/" || p == "" {
		return dbus.Variant{}, nil
	}
	match := []dbus.MatchOption{dbus.WithMatchObjectPath(p), dbus.WithMatchInterface(ssPrompt), dbus.WithMatchMember("Completed")}
	if err := s.conn.AddMatchSignal(match...); err != nil {
		return dbus.Variant{}, err
	}
	defer s.conn.RemoveMatchSignal(match...)
	ch := make(chan *dbus.Signal, 4)
	s.conn.Signal(ch)
	defer s.conn.RemoveSignal(ch)
	if err := s.conn.Object(ssName, p).Call(ssPrompt+".Prompt", 0, "").Err; err != nil {
		return dbus.Variant{}, err
	}
	timeout := time.After(promptTimeout)
	for {
		select {
		case sig := <-ch:
			if sig.Path != p || len(sig.Body) < 2 {
				continue
			}
			if dismissed, _ := sig.Body[0].(bool); dismissed {
				return dbus.Variant{}, errors.New("the keyring dialog was dismissed")
			}
			v, _ := sig.Body[1].(dbus.Variant)
			return v, nil
		case <-timeout:
			return dbus.Variant{}, errors.New("no answer to the keyring dialog")
		}
	}
}

func (s *secretService) unlock(path dbus.ObjectPath) error {
	v, err := s.prop(path, ssCollection, "Locked")
	if err != nil {
		return err
	}
	if locked, _ := v.Value().(bool); !locked {
		return nil
	}
	var unlocked []dbus.ObjectPath
	var p dbus.ObjectPath
	if err := s.svc.Call(ssService+".Unlock", 0, []dbus.ObjectPath{path}).Store(&unlocked, &p); err != nil {
		return err
	}
	if len(unlocked) > 0 {
		return nil
	}
	_, err = s.prompt(p)
	return err
}

func (s *secretService) defaultCollection() dbus.ObjectPath {
	var p dbus.ObjectPath
	if s.svc.Call(ssService+".ReadAlias", 0, "default").Store(&p) != nil {
		return "/"
	}
	return p
}

func (s *secretService) collections() ([]dbus.ObjectPath, error) {
	v, err := s.prop(ssPath, ssService, "Collections")
	if err != nil {
		return nil, err
	}
	paths, _ := v.Value().([]dbus.ObjectPath)
	return paths, nil
}

func (s *secretService) label(path dbus.ObjectPath, iface string) string {
	v, err := s.prop(path, iface, "Label")
	if err != nil {
		return ""
	}
	l, _ := v.Value().(string)
	return l
}

// isTransient reports the in-memory "session" collection of GNOME Keyring,
// which is emptied at logout and not worth saving.
func isTransient(path dbus.ObjectPath) bool {
	return strings.HasSuffix(string(path), "/collection/session")
}

// exportKeyring reads every item of every persistent collection. A locked
// collection is unlocked first, which may show the desktop's password dialog.
func exportKeyring() (*KeyringDump, error) {
	s, err := openSecretService()
	if err != nil {
		return nil, err
	}
	defer s.Close()
	paths, err := s.collections()
	if err != nil {
		return nil, err
	}
	def := s.defaultCollection()
	dump := &KeyringDump{}
	for _, cp := range paths {
		if isTransient(cp) {
			continue
		}
		label := s.label(cp, ssCollection)
		if err := s.unlock(cp); err != nil {
			warn("keyring %q: %v; its secrets are not saved", label, err)
			continue
		}
		v, err := s.prop(cp, ssCollection, "Items")
		if err != nil {
			warn("keyring %q: %v", label, err)
			continue
		}
		items, _ := v.Value().([]dbus.ObjectPath)
		col := KeyringCollection{Label: label, Default: cp == def}
		for _, ip := range items {
			var sec ssSecret
			if err := s.conn.Object(ssName, ip).Call(ssItem+".GetSecret", 0, s.session).Store(&sec); err != nil {
				warn("keyring %q: skipping an item: %v", label, err)
				continue
			}
			it := KeyringItem{Label: s.label(ip, ssItem), Secret: sec.Value, ContentType: sec.ContentType}
			if av, err := s.prop(ip, ssItem, "Attributes"); err == nil {
				it.Attributes, _ = av.Value().(map[string]string)
			}
			col.Items = append(col.Items, it)
		}
		dump.Collections = append(dump.Collections, col)
	}
	if len(dump.Collections) == 0 {
		return nil, errors.New("no keyring could be read")
	}
	return dump, nil
}

// targetCollection finds the collection of this system that matches c,
// creating it when needed (the keyring then asks for a password).
func (s *secretService) targetCollection(c KeyringCollection) (dbus.ObjectPath, error) {
	if c.Default {
		if p := s.defaultCollection(); p != "/" {
			return p, nil
		}
	} else {
		paths, err := s.collections()
		if err != nil {
			return "", err
		}
		for _, p := range paths {
			if !isTransient(p) && s.label(p, ssCollection) == c.Label {
				return p, nil
			}
		}
	}
	alias := ""
	if c.Default {
		alias = "default"
	}
	props := map[string]dbus.Variant{ssCollection + ".Label": dbus.MakeVariant(c.Label)}
	var col, p dbus.ObjectPath
	if err := s.svc.Call(ssService+".CreateCollection", 0, props, alias).Store(&col, &p); err != nil {
		return "", err
	}
	if col == "/" {
		v, err := s.prompt(p)
		if err != nil {
			return "", err
		}
		col, _ = v.Value().(dbus.ObjectPath)
		if col == "" || col == "/" {
			return "", errors.New("the keyring was not created")
		}
	}
	return col, nil
}

// importKeyring adds the saved items to the keyring of this system. Items
// with the same attributes are replaced, so running it twice is harmless.
func importKeyring(d *KeyringDump) (added, failed int, err error) {
	s, err := openSecretService()
	if err != nil {
		return 0, 0, err
	}
	defer s.Close()
	for _, c := range d.Collections {
		col, err := s.targetCollection(c)
		if err == nil {
			err = s.unlock(col)
		}
		if err != nil {
			warn("keyring %q: %v; %s not restored", c.Label, err, plural(len(c.Items), "item"))
			failed += len(c.Items)
			continue
		}
		for _, it := range c.Items {
			attrs := it.Attributes
			if attrs == nil {
				attrs = map[string]string{}
			}
			props := map[string]dbus.Variant{
				ssItem + ".Label":      dbus.MakeVariant(it.Label),
				ssItem + ".Attributes": dbus.MakeVariant(attrs),
			}
			ct := it.ContentType
			if ct == "" {
				ct = "text/plain"
			}
			sec := ssSecret{Session: s.session, Parameters: []byte{}, Value: it.Secret, ContentType: ct}
			var item, p dbus.ObjectPath
			err := s.conn.Object(ssName, col).Call(ssCollection+".CreateItem", 0, props, sec, true).Store(&item, &p)
			if err == nil && item == "/" {
				_, err = s.prompt(p)
			}
			if err != nil {
				warn("keyring %q: %q: %v", c.Label, it.Label, err)
				failed++
				continue
			}
			added++
		}
	}
	return added, failed, nil
}

// readKeyringDump reads the keyring entry, which directly follows the manifest.
func readKeyringDump(file, pass string) (*KeyringDump, error) {
	r, err := openHop(file, pass)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	for {
		hdr, err := r.tr.Next()
		if err == io.EOF {
			return nil, errors.New("the keyring is missing from the .hop")
		}
		if err != nil {
			return nil, err
		}
		if hdr.Name == keyringTar {
			var d KeyringDump
			if err := json.NewDecoder(r.tr).Decode(&d); err != nil {
				return nil, fmt.Errorf("damaged keyring entry: %w", err)
			}
			return &d, nil
		}
		if hdr.Name != manifestTar {
			return nil, errors.New("the keyring is missing from the .hop")
		}
	}
}
