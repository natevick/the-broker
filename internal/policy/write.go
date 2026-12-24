package policy

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"strconv"
	"strings"

	"broker/internal/jscompat"
	"broker/internal/textdiff"
)

const MaxWriteBytes = 1024 * 1024

const LintRefusedMessage = "Candidate policy REFUSED by the linter/canary battery — NOT written. Fix the flagged rules and resubmit."

const UnchangedMessage = "Candidate is byte-identical to the live policy — nothing to do."

const RollbackMessage = "Written policy failed post-write lint — ROLLED BACK to previous. No change applied."

type WriteVerdict struct {
	Proceed     bool
	Status      int
	Error       string
	Errors      []string
	Unchanged   bool
	Diff        string
	Bytes       int
	SHA256      string
	AuditReason string
}

func BackupPath(policyPath string) string { return policyPath + ".prev" }

func TempPath(policyPath string, pid, requestID int) string {
	return filepath.Join(nodeDirname(policyPath), ".policy-write."+strconv.Itoa(pid)+"."+strconv.Itoa(requestID)+".tmp")
}

func ByteLength(content string) int { return len(jscompat.ToUTF8(content)) }

func SHA256Hex(content string) string {
	sum := sha256.Sum256(jscompat.ToUTF8(content))
	return hex.EncodeToString(sum[:])
}

func (e *Engine) CheckWrite(content any, oldContent *string) WriteVerdict {
	text, isText := content.(string)
	if !isText || jscompat.Trim(text) == "" {
		return WriteVerdict{Status: 400, Error: "policyWrite requires { content: <non-empty string> }"}
	}
	bytes := ByteLength(text)
	if bytes > MaxWriteBytes {
		return WriteVerdict{Status: 400, Error: "Candidate policy too large (" + strconv.Itoa(bytes) + " > " + strconv.Itoa(MaxWriteBytes) + " bytes). NOT written.", Bytes: bytes}
	}
	verdict := WriteVerdict{Bytes: bytes}
	if lint := e.LintCandidate(text); !lint.OK {
		verdict.Status = 403
		verdict.Error = LintRefusedMessage
		verdict.Errors = lint.Errors
		verdict.AuditReason = "candidate failed linter: " + jscompat.Slice(JoinErrors(lint.Errors), 0, 500)
		return verdict
	}
	if oldContent != nil && *oldContent == text {
		verdict.Status = 200
		verdict.Unchanged = true
		verdict.Error = UnchangedMessage
		return verdict
	}
	verdict.Proceed = true
	verdict.Diff = textdiff.RenderDiff(oldContent, text)
	verdict.SHA256 = SHA256Hex(text)
	return verdict
}

func nodeDirname(p string) string {
	trimmed := strings.TrimRight(p, "/")
	if trimmed == "" && p != "" {
		return "/"
	}
	return filepath.Dir(trimmed)
}
