package main

import (
	"bytes"
	"encoding/json"
	"strconv"
)

const (
	apcIntro      = "\x1b_rex1;"
	maxAPCBody    = 64 << 10
	escByte       = 0x1b
	apcTerminator = '\\'
)

type rexMessage struct {
	Type     string `json:"type"`
	Cols     int    `json:"cols"`
	Rows     int    `json:"rows"`
	ExitCode int    `json:"exit_code"`
}

type filterMode int

const (
	modeText filterMode = iota
	modeMatch
	modeBody
	modeBodyEsc
)

type streamFilter struct {
	prefix     []byte
	inSnapshot bool
	mode       filterMode
	matched    int
	held       []byte
	body       []byte
	onMessage  func(rexMessage)
}

func newStreamFilter(nonce uint64, onMessage func(rexMessage)) *streamFilter {
	return &streamFilter{
		prefix:     []byte(apcIntro + strconv.FormatUint(nonce, 10) + ";"),
		inSnapshot: true,
		onMessage:  onMessage,
	}
}

func (f *streamFilter) Feed(chunk []byte, emit func([]byte)) {
	for i := 0; i < len(chunk); {
		switch f.mode {
		case modeText:
			j := bytes.IndexByte(chunk[i:], escByte)
			if j < 0 {
				f.emit(chunk[i:], emit)
				return
			}
			f.emit(chunk[i:i+j], emit)
			f.mode, f.matched = modeMatch, 1
			f.held = append(f.held[:0], escByte)
			i += j + 1
		case modeMatch:
			b := chunk[i]
			if b == f.prefix[f.matched] {
				f.held = append(f.held, b)
				f.matched++
				i++
				if f.matched == len(f.prefix) {
					f.mode, f.body = modeBody, f.body[:0]
				}
				continue
			}
			f.emit(f.held, emit)
			f.held = f.held[:0]
			f.mode = modeText
		case modeBody:
			b := chunk[i]
			i++
			if b == escByte {
				f.mode = modeBodyEsc
				continue
			}
			f.appendBody(b)
		case modeBodyEsc:
			b := chunk[i]
			i++
			if b == apcTerminator {
				f.finishMessage()
				continue
			}
			f.appendBody(escByte)
			f.appendBody(b)
			if f.mode == modeBodyEsc {
				f.mode = modeBody
			}
		}
	}
}

func (f *streamFilter) appendBody(b byte) {
	if len(f.body) >= maxAPCBody {
		f.mode, f.body = modeText, f.body[:0]
		return
	}
	f.body = append(f.body, b)
}

func (f *streamFilter) finishMessage() {
	var msg rexMessage
	if json.Unmarshal(f.body, &msg) == nil {
		if f.inSnapshot && msg.Type == "resize" {
			f.inSnapshot = false
		}
		if f.onMessage != nil {
			f.onMessage(msg)
		}
	}
	f.mode, f.body = modeText, f.body[:0]
}

func (f *streamFilter) emit(p []byte, emit func([]byte)) {
	if f.inSnapshot || len(p) == 0 {
		return
	}
	emit(p)
}
