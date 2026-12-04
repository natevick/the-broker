package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"

	webpush "github.com/SherClockHolmes/webpush-go"
)

type VAPIDKeys struct {
	Private string `json:"private"`
	Public  string `json:"public"`
}

var (
	vapidMailtoRE = regexp.MustCompile(`^mailto:[^\s@:]+@[^\s@:]+\.[^\s@:]+$`)
	vapidHostRE   = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$`)
)

const vapidSubjectHelp = "BROKER_WEB_VAPID_SUBJECT must be mailto:you@example.com or an https URL such as https://broker.example.ts.net"

func parseVAPIDSubject(raw string) (string, error) {
	if raw == "" {
		return "", errors.New("BROKER_WEB_VAPID_SUBJECT is unset")
	}
	if vapidMailtoRE.MatchString(raw) {
		return raw, nil
	}
	if !strings.HasPrefix(raw, "https://") || tokenHasSpace(raw) || tokenHasControlOrFormat(raw) {
		return "", errors.New(vapidSubjectHelp)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || !vapidHostRE.MatchString(u.Hostname()) || u.Fragment != "" || u.Opaque != "" {
		return "", errors.New(vapidSubjectHelp)
	}
	return raw, nil
}

func loadVAPID(path string) (VAPIDKeys, error) {
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		priv, pub, err := webpush.GenerateVAPIDKeys()
		if err != nil {
			return VAPIDKeys{}, err
		}
		keys := VAPIDKeys{Private: priv, Public: pub}
		raw, err := json.Marshal(keys)
		if err != nil {
			return VAPIDKeys{}, err
		}
		if err := writeFileAtomic(path, raw); err != nil {
			return VAPIDKeys{}, err
		}
		return keys, nil
	case err != nil:
		return VAPIDKeys{}, err
	}
	if err := refuseLooseFile(path, info); err != nil {
		return VAPIDKeys{}, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return VAPIDKeys{}, err
	}
	var keys VAPIDKeys
	if err := json.Unmarshal(raw, &keys); err != nil {
		return VAPIDKeys{}, fmt.Errorf("%s: %w", path, err)
	}
	if keys.Private == "" || keys.Public == "" {
		return VAPIDKeys{}, fmt.Errorf("%s is missing a key", path)
	}
	return keys, nil
}
