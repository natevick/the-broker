package main

import "time"

const maxLiveCeremonies = 4

type heldCeremony[V any] struct {
	challenge string
	value     V
	expires   time.Time
}

type ceremonyBook[V any] struct {
	live map[string][]heldCeremony[V]
}

func newCeremonyBook[V any]() ceremonyBook[V] {
	return ceremonyBook[V]{live: map[string][]heldCeremony[V]{}}
}

func (b *ceremonyBook[V]) put(owner, challenge string, value V, now, expires time.Time) {
	kept := b.live[owner][:0]
	for _, held := range b.live[owner] {
		if !now.After(held.expires) {
			kept = append(kept, held)
		}
	}
	kept = append(kept, heldCeremony[V]{challenge, value, expires})
	if len(kept) > maxLiveCeremonies {
		kept = kept[len(kept)-maxLiveCeremonies:]
	}
	b.live[owner] = kept
}

func (b *ceremonyBook[V]) take(owner, challenge string, now time.Time, accept func(V) bool) (V, bool) {
	held := b.live[owner]
	for i, c := range held {
		if c.challenge != challenge || (accept != nil && !accept(c.value)) {
			continue
		}
		rest := append(held[:i:i], held[i+1:]...)
		if len(rest) == 0 {
			delete(b.live, owner)
		} else {
			b.live[owner] = rest
		}
		if now.After(c.expires) {
			break
		}
		return c.value, true
	}
	var none V
	return none, false
}

func (b *ceremonyBook[V]) clear(owner string) {
	delete(b.live, owner)
}
