package accounts

import (
	"errors"
	"strings"
	"time"
)

// Writing an account together with its key (H3.1c). Which key belongs to which
// endpoint is one decision, so the check, the key file and the table entry
// change under one lock, and either all of them do or none does.

var (
	// ErrKeyNeeded: the write would take a kept key to another endpoint.
	ErrKeyNeeded = errors.New("hesabın taban URL'si ya da anahtar kaynağı değişince API anahtarı yeniden girilmeli")
	// ErrBrandChange: an account of an API brand stays of that brand.
	ErrBrandChange = errors.New("hesabın markası değiştirilemez; yeni bir hesap ekleyin")
	// ErrKeyAuth: a key on an account that does not use one.
	ErrKeyAuth = errors.New("api_key yalnız auth: api-key hesabında kullanılır")
	// ErrNoChange: there is no such write to take back (any more).
	ErrNoChange = errors.New("bu hesap değişikliği geri alınamaz: süresi dolmuş, zaten geri alınmış ya da ardından hesaplar değişmiş")
)

// revertWindow is how long a write can be taken back; a replaced key is held
// in memory that long. The caller does it within the same request of its own.
const revertWindow = time.Minute

// KeyWrite is what a write carries besides the account itself.
type KeyWrite struct {
	SecretsDir string
	// Key is a newly typed key; empty keeps the one there is.
	Key string
	// ChangeID names the write for Revert; empty makes it final.
	ChangeID string
}

// accountChange is the table's last write, while it can be taken back.
type accountChange struct {
	id      string
	account string
	prior   *Account // nil: the write added the account
	undoKey func() error
	// expires ends the window, whether or not the timer that drops the record
	// has run by then (it may be waiting for the lock).
	expires time.Time
	// seq is all the timer holds of the record, so that the replaced key in
	// undoKey goes with the record and not when the timer does.
	seq uint64
}

// AddWithKey adds a, keeping w.Key for it. It returns a as stored.
func (t *Table) AddWithKey(a Account, w KeyWrite) (Account, error) {
	t.writes.Lock()
	defer t.writes.Unlock()
	a, err := withKey(a, w)
	if err != nil {
		return a, err
	}
	// Before the key is written: the file of an existing account is its own.
	if _, taken := t.Resolve(a.ID); taken {
		return a, ErrDuplicateID
	}
	if w.Key == "" && namesSecret(Account{}, a) {
		return a, ErrKeyNeeded
	}
	undo, err := commitWithKey(a, w, func() error { return t.add(a) })
	if err != nil {
		return a, err
	}
	t.remember(accountChange{id: w.ChangeID, account: a.ID, undoKey: undo})
	return a, nil
}

// UpdateWithKey replaces the account a.ID, its key too when w carries one. It
// returns a as stored.
func (t *Table) UpdateWithKey(a Account, w KeyWrite) (Account, error) {
	t.writes.Lock()
	defer t.writes.Unlock()
	a, err := withKey(a, w)
	if err != nil {
		return a, err
	}
	prior, ok := t.Resolve(a.ID)
	if !ok {
		return a, ErrNotFound
	}
	if (NativeOnlyBrand(prior.Brand) || NativeOnlyBrand(a.Brand)) && !strings.EqualFold(prior.Brand, a.Brand) {
		return a, ErrBrandChange
	}
	if w.Key == "" && (movesKey(prior, a) || namesSecret(prior, a)) {
		return a, ErrKeyNeeded
	}
	undo, err := commitWithKey(a, w, func() error { return t.update(a.ID, a) })
	if err != nil {
		return a, err
	}
	t.remember(accountChange{id: w.ChangeID, account: a.ID, prior: &prior, undoKey: undo})
	return a, nil
}

// RemoveWithKey deletes the account and the key the gateway keeps for it, the
// key first: when that fails the account is still there to try again with. A
// file the account only refers to stays. An unknown id is ErrNotFound, and a
// key left behind under it goes too.
func (t *Table) RemoveWithKey(id, secretsDir string) error {
	t.writes.Lock()
	defer t.writes.Unlock()
	if err := removeKey(secretsDir, id); err != nil {
		return err
	}
	return t.remove(id)
}

// Revert takes back the write called changeID of account id: the account and
// the key are again what they were before it. Only the table's last write can
// be taken back, and once. After any other (of another account, a roster, a
// revert) the state before this one may not be what anybody wants back, and
// nothing changes: ErrNoChange.
func (t *Table) Revert(id, changeID string) error {
	t.writes.Lock()
	defer t.writes.Unlock()
	c := t.last
	if c != nil && !time.Now().Before(c.expires) {
		t.last = nil
		return ErrNoChange
	}
	if c == nil || changeID == "" || c.id != changeID || c.account != id {
		return ErrNoChange
	}
	if err := c.undoKey(); err != nil {
		return err
	}
	// The account is there as the write left it, or t.last were gone. Either
	// call drops t.last, and with it the old key.
	if c.prior == nil {
		return t.remove(id)
	}
	return t.update(id, *c.prior)
}

func withKey(a Account, w KeyWrite) (Account, error) {
	if w.Key != "" {
		a.SecretRef = SecretRefFor(a.ID)
	}
	if err := validate(a); err != nil {
		return a, err
	}
	if w.Key != "" && a.EffectiveAuth() != AuthAPIKey {
		return a, ErrKeyAuth
	}
	return a, nil
}

// commitWithKey keeps the key and then runs commit; a commit that fails puts
// the key before it back.
func commitWithKey(a Account, w KeyWrite, commit func() error) (undo func() error, err error) {
	undo = func() error { return nil }
	if w.Key != "" {
		if undo, err = saveKey(w.SecretsDir, a, w.Key); err != nil {
			return nil, err
		}
	}
	if err := commit(); err != nil {
		// Should this fail too, the new key stays bound to the endpoint it was
		// typed for, and the account there is cannot send it elsewhere.
		return nil, errors.Join(err, undo())
	}
	return undo, nil
}

// movesKey: next would send prior's key to another endpoint. A file the user
// put there for a CLI brand is theirs to point where they like, as ever.
func movesKey(prior, next Account) bool {
	return prior.SecretRef != "" && (NativeOnlyBrand(prior.Brand) || isKeyRef(prior.SecretRef)) && prior.endpoint() != next.endpoint()
}

// namesSecret: an API brand's account picks another secret than it had. A
// caller that could do that could send any file in the secrets directory to a
// base URL of its own choice.
func namesSecret(prior, next Account) bool {
	return NativeOnlyBrand(next.Brand) && next.SecretRef != "" && next.SecretRef != prior.SecretRef
}

// remember keeps c, the write just made, for Revert. Callers hold t.writes.
func (t *Table) remember(c accountChange) {
	if c.id == "" {
		return
	}
	t.changes++
	c.seq = t.changes
	c.expires = time.Now().Add(revertWindow)
	t.last = &c
	seq := c.seq
	time.AfterFunc(revertWindow, func() {
		t.writes.Lock()
		defer t.writes.Unlock()
		// By number: a later write may go by the same name.
		if t.last != nil && t.last.seq == seq {
			t.last = nil
		}
	})
}
