package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
)

const (
	exitFailure = 1
	exitUsage   = 2
)

var errorCodeRE = regexp.MustCompile(`^[a-z0-9_]{1,48}$`)

type herdrErrorReply struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

type cliError struct {
	Code    string
	Message string
	Exit    int
}

func (e *cliError) Error() string { return e.Code + ": " + e.Message }

func failf(code, format string, args ...any) *cliError {
	return &cliError{Code: code, Message: fmt.Sprintf(format, args...), Exit: exitFailure}
}

func usagef(format string, args ...any) *cliError {
	return &cliError{Code: "usage", Message: fmt.Sprintf(format, args...), Exit: exitUsage}
}

func asCLIError(err error) *cliError {
	var ce *cliError
	if errors.As(err, &ce) {
		return ce
	}
	var ae *apiError
	if errors.As(err, &ae) {
		return &cliError{Code: apiErrorCode(ae), Message: cleanText(ae.Message), Exit: exitFailure}
	}
	return &cliError{Code: "internal", Message: cleanText(err.Error()), Exit: exitFailure}
}

func apiErrorCode(ae *apiError) string {
	if errorCodeRE.MatchString(ae.Code) {
		return "rex_" + ae.Code
	}
	return "rex_error"
}

func writeError(w io.Writer, err error) int {
	ce := asCLIError(err)
	body := struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}{}
	body.Error.Code, body.Error.Message = ce.Code, ce.Message
	raw, _ := json.Marshal(body)
	fmt.Fprintf(w, "%s\n", raw)
	return ce.Exit
}

func cleanText(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r >= 0x80 && r <= 0x9f {
			return ' '
		}
		return r
	}, s)
}
