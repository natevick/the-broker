package main

import (
	"bytes"
	"unicode/utf8"
)

const (
	maxMouseSeq     = 32
	wheelButtonFlag = 64
	wheelDirMask    = 3
	wheelUpNotch    = 0
	wheelDownNotch  = 1
)

type wheelEvent struct {
	Up   bool
	Cx   int
	Cy   int
	Raw  []byte
	Side bool
}

type inputItem struct {
	Data  []byte
	Wheel *wheelEvent
}

type inputParser struct {
	pending []byte
}

func (p *inputParser) Feed(data []byte) []inputItem {
	buf := append(p.pending, data...)
	p.pending = nil
	var items []inputItem
	var plain []byte
	flush := func() {
		if len(plain) > 0 {
			items = append(items, inputItem{Data: plain})
			plain = nil
		}
	}
	for i := 0; i < len(buf); {
		if buf[i] != escByte {
			j := bytes.IndexByte(buf[i:], escByte)
			end := len(buf)
			if j >= 0 {
				end = i + j
			}
			plain = append(plain, buf[i:end]...)
			i = end
			continue
		}
		w, n, state := parseMouse(buf[i:])
		switch state {
		case seqComplete:
			if w != nil {
				flush()
				items = append(items, inputItem{Wheel: w})
			} else {
				plain = append(plain, buf[i:i+n]...)
			}
			i += n
		case seqPartial:
			p.pending = append([]byte(nil), buf[i:]...)
			i = len(buf)
		default:
			plain = append(plain, buf[i])
			i++
		}
	}
	if keep := incompleteRuneTail(plain); keep > 0 {
		p.pending = append(append([]byte(nil), plain[len(plain)-keep:]...), p.pending...)
		plain = plain[:len(plain)-keep]
	}
	flush()
	return items
}

func (p *inputParser) Pending() bool { return len(p.pending) > 0 }

func (p *inputParser) PendingIsEscape() bool { return len(p.pending) > 0 && p.pending[0] == escByte }

func (p *inputParser) Flush() []inputItem {
	if len(p.pending) == 0 {
		return nil
	}
	out := []inputItem{{Data: p.pending}}
	p.pending = nil
	return out
}

func incompleteRuneTail(b []byte) int {
	for back := 1; back <= min(utf8.UTFMax-1, len(b)); back++ {
		tail := b[len(b)-back:]
		if !utf8.RuneStart(tail[0]) {
			continue
		}
		if tail[0] < 0xC2 {
			return 0
		}
		if !utf8.FullRune(tail) {
			return back
		}
		return 0
	}
	return 0
}

type seqState int

const (
	seqNone seqState = iota
	seqPartial
	seqComplete
)

func parseMouse(b []byte) (*wheelEvent, int, seqState) {
	intro := []byte{escByte, '[', '<'}
	for i := 0; i < len(intro); i++ {
		if i >= len(b) {
			return nil, 0, seqPartial
		}
		if b[i] != intro[i] {
			return nil, 0, seqNone
		}
	}
	params := [3]int{}
	field, digits := 0, 0
	for i := 3; i < len(b) && i < maxMouseSeq; i++ {
		c := b[i]
		switch {
		case c >= '0' && c <= '9':
			params[field] = params[field]*10 + int(c-'0')
			digits++
			if params[field] > 1<<20 {
				return nil, 0, seqNone
			}
		case c == ';' && digits > 0 && field < 2:
			field++
			digits = 0
		case (c == 'M' || c == 'm') && field == 2 && digits > 0:
			n := i + 1
			return wheelFrom(params, c, b[:n]), n, seqComplete
		default:
			return nil, 0, seqNone
		}
	}
	if len(b) >= maxMouseSeq {
		return nil, 0, seqNone
	}
	return nil, 0, seqPartial
}

func wheelFrom(params [3]int, final byte, raw []byte) *wheelEvent {
	btn := params[0]
	if final != 'M' || btn&wheelButtonFlag == 0 {
		return nil
	}
	dir := btn & wheelDirMask
	return &wheelEvent{Up: dir == wheelUpNotch, Side: dir > wheelDownNotch, Cx: params[1], Cy: params[2], Raw: append([]byte(nil), raw...)}
}
