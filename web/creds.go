package main

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
)

const labelLimit = 64

type StoredCredential struct {
	ID         string              `json:"id"`
	Label      string              `json:"label"`
	Created    time.Time           `json:"created"`
	LastUsed   time.Time           `json:"lastUsed"`
	Credential webauthn.Credential `json:"credential"`
}

type credFile struct {
	UserHandle  []byte             `json:"userHandle"`
	Credentials []StoredCredential `json:"credentials"`
}

type CredStore struct {
	mu    sync.Mutex
	path  string
	owner string
	clock func() time.Time
	file  credFile
}

func openCredStore(path, owner string, clock func() time.Time) (*CredStore, error) {
	s := &CredStore{path: path, owner: owner, clock: clock}
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		s.file.UserHandle = make([]byte, 32)
		if _, err := rand.Read(s.file.UserHandle); err != nil {
			return nil, err
		}
		return s, nil
	case err != nil:
		return nil, err
	}
	if err := refuseLooseFile(path, info); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &s.file); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if len(s.file.UserHandle) == 0 {
		return nil, fmt.Errorf("%s has no user handle", path)
	}
	return s, nil
}

func (s *CredStore) saveLocked() error {
	raw, err := json.MarshalIndent(s.file, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(s.path, raw)
}

func credID(raw []byte) string { return base64.RawURLEncoding.EncodeToString(raw) }

type waUser struct {
	handle []byte
	name   string
	creds  []webauthn.Credential
}

func (u waUser) WebAuthnID() []byte                         { return u.handle }
func (u waUser) WebAuthnName() string                       { return u.name }
func (u waUser) WebAuthnDisplayName() string                { return u.name }
func (u waUser) WebAuthnCredentials() []webauthn.Credential { return u.creds }

func (s *CredStore) User() waUser {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := waUser{handle: bytes.Clone(s.file.UserHandle), name: s.owner}
	for _, c := range s.file.Credentials {
		u.creds = append(u.creds, c.Credential)
	}
	return u
}

func (s *CredStore) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.file.Credentials)
}

func (s *CredStore) Has(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.file.Credentials {
		if c.ID == id {
			return true
		}
	}
	return false
}

func (s *CredStore) Descriptor(id string) (protocol.CredentialDescriptor, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.file.Credentials {
		if c.ID == id {
			return c.Credential.Descriptor(), true
		}
	}
	return protocol.CredentialDescriptor{}, false
}

func (s *CredStore) List() []StoredCredential {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]StoredCredential(nil), s.file.Credentials...)
}

func (s *CredStore) Add(c webauthn.Credential, label string) (StoredCredential, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := credID(c.ID)
	for _, existing := range s.file.Credentials {
		if existing.ID == id {
			return StoredCredential{}, errors.New("credential already enrolled")
		}
	}
	label = cleanLine(strings.TrimSpace(label))
	if label == "" {
		label = "passkey"
	}
	if r := []rune(label); len(r) > labelLimit {
		label = string(r[:labelLimit])
	}
	sc := StoredCredential{ID: id, Label: label, Created: s.clock(), Credential: c}
	s.file.Credentials = append(s.file.Credentials, sc)
	if err := s.saveLocked(); err != nil {
		s.file.Credentials = s.file.Credentials[:len(s.file.Credentials)-1]
		return StoredCredential{}, err
	}
	return sc, nil
}

func (s *CredStore) RecordUse(c *webauthn.Credential) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := credID(c.ID)
	for i := range s.file.Credentials {
		if s.file.Credentials[i].ID == id {
			s.file.Credentials[i].Credential = *c
			s.file.Credentials[i].LastUsed = s.clock()
			return s.saveLocked()
		}
	}
	return errors.New("credential is not enrolled")
}

func (s *CredStore) Revoke(prefix string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if prefix == "" {
		return "", errors.New("credential id is required")
	}
	match := -1
	for i, c := range s.file.Credentials {
		if strings.HasPrefix(c.ID, prefix) {
			if match >= 0 {
				return "", errors.New("credential id prefix is ambiguous")
			}
			match = i
		}
	}
	if match < 0 {
		return "", errors.New("no such credential")
	}
	removed := s.file.Credentials[match]
	next := append(append([]StoredCredential(nil), s.file.Credentials[:match]...), s.file.Credentials[match+1:]...)
	prev := s.file.Credentials
	s.file.Credentials = next
	if err := s.saveLocked(); err != nil {
		s.file.Credentials = prev
		return "", err
	}
	return removed.ID, nil
}
