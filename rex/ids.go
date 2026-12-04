package main

import (
	"regexp"
	"strings"
)

var (
	idRE        = regexp.MustCompile(`^[A-Za-z0-9:_.-]{1,64}$`)
	machineRE   = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)
	sshTargetRE = regexp.MustCompile(`^[A-Za-z0-9_.@-]{1,64}$`)
	binPathRE   = regexp.MustCompile(`^[A-Za-z0-9_./-]{1,128}$`)
	envNameRE   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)
)

func validID(s string) bool {
	return idRE.MatchString(s) && !strings.HasPrefix(s, "-")
}

func validPrefixedID(s, kind string) bool {
	return validID(s) && strings.HasPrefix(s, kind+":")
}

func validMachine(s string) bool { return machineRE.MatchString(s) && !strings.HasPrefix(s, "-") }

func validSSHTarget(s string) bool { return sshTargetRE.MatchString(s) && !strings.HasPrefix(s, "-") }

func validBinPath(s string) bool { return binPathRE.MatchString(s) && !strings.HasPrefix(s, "-") }
