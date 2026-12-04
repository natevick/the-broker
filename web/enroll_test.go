package main

import (
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestEnrollCodeIsSingleUse(t *testing.T) {
	clock := newFakeClock()
	codes := newEnrollCodes(clock.Now)
	code, _, err := codes.Issue()
	if err != nil {
		t.Fatal(err)
	}
	if !codes.Valid(strings.ToLower(code)) || !codes.Valid(strings.ReplaceAll(code, "-", "")) {
		t.Fatal("code should match case-insensitively and without the dash")
	}
	if !codes.Consume(code) {
		t.Fatal("first use must succeed")
	}
	if codes.Consume(code) || codes.Valid(code) {
		t.Fatal("a consumed code must never validate again")
	}
}

func TestEnrollCodeExpiresAfterTenMinutes(t *testing.T) {
	clock := newFakeClock()
	codes := newEnrollCodes(clock.Now)
	code, expires, _ := codes.Issue()
	if got := expires.Sub(clock.Now()); got != 10*time.Minute {
		t.Fatalf("ttl %v", got)
	}
	clock.Advance(10 * time.Minute)
	if !codes.Valid(code) {
		t.Fatal("code should still be valid at exactly the TTL")
	}
	clock.Advance(time.Second)
	if codes.Valid(code) || codes.Consume(code) {
		t.Fatal("code must expire after 10 minutes")
	}
}

func TestIssuingANewCodeRevokesTheOldOne(t *testing.T) {
	codes := newEnrollCodes(newFakeClock().Now)
	first, _, _ := codes.Issue()
	second, _, _ := codes.Issue()
	if first == second || codes.Valid(first) || !codes.Valid(second) {
		t.Fatal("only the newest code may be valid")
	}
}

func TestEnrollCodeShape(t *testing.T) {
	code, _, _ := newEnrollCodes(newFakeClock().Now).Issue()
	if len(code) != enrollLength+1 || code[enrollLength/2] != '-' {
		t.Fatalf("code %q", code)
	}
}

func TestPeerUIDCheckRefusesOtherUsers(t *testing.T) {
	if !peerAllowed(1000, 1000) || peerAllowed(1001, 1000) || peerAllowed(0, 1000) {
		t.Fatal("only the server uid may use the admin socket")
	}
	path := filepath.Join(shortTempDir(t), "p.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		c, _ := ln.Accept()
		accepted <- c
	}()
	client, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	server := <-accepted
	defer server.Close()
	if err := checkPeer(server, uint32(os.Getuid())); err != nil {
		t.Fatalf("same uid refused: %v", err)
	}
	if err := checkPeer(server, uint32(os.Getuid())+1); err == nil {
		t.Fatal("a different server uid must refuse this peer")
	}
}

func TestAdminSocketIsOwnerOnlyAndRunsEnrollAndRevoke(t *testing.T) {
	fx := newFixture(t)
	path := filepath.Join(shortTempDir(t), "admin.sock")
	ctx := t.Context()
	api := &adminAPI{codes: fx.codes, creds: fx.creds, sessions: fx.sessions, terms: fx.app.terms, push: fx.push, origin: testOrigin, log: fx.app.log}
	if err := serveAdmin(ctx, path, api); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("admin socket mode %o", info.Mode().Perm())
	}
	var out struct {
		Code string `json:"code"`
		URL  string `json:"url"`
	}
	if err := adminCall(path, "POST", "/enroll", nil, &out); err != nil {
		t.Fatal(err)
	}
	if !fx.codes.Valid(out.Code) || out.URL != testOrigin+"/enroll" {
		t.Fatalf("enroll reply %+v", out)
	}
	auth := fx.enrolled(phoneAddr)
	var rows []struct {
		ID    string `json:"id"`
		Label string `json:"label"`
	}
	if err := adminCall(path, "GET", "/credentials", nil, &rows); err != nil || len(rows) != 1 || rows[0].ID != b64(auth.credID) {
		t.Fatalf("list %+v %v", rows, err)
	}
	boundSession, _ := fx.sessions.Create(rows[0].ID, "nPHONE")
	var revoked struct {
		Revoked string `json:"revoked"`
	}
	if err := adminCall(path, "POST", "/credentials/revoke", map[string]string{"id": rows[0].ID[:8]}, &revoked); err != nil || revoked.Revoked != rows[0].ID {
		t.Fatalf("revoke %+v %v", revoked, err)
	}
	if fx.creds.Count() != 0 {
		t.Fatal("credential still stored")
	}
	if _, fault := fx.sessions.Get(boundSession.ID, "nPHONE", false); fault != faultUnknown {
		t.Fatalf("session bound to a revoked credential survived: %q", fault)
	}
	if err := adminCall(path, "POST", "/credentials/revoke", map[string]string{"id": "nope"}, &revoked); err == nil {
		t.Fatal("revoking an unknown credential must fail")
	}
}

func TestEnrollPageAPIRefusesWithoutAValidCode(t *testing.T) {
	fx := newFixture(t)
	for _, code := range []string{"", "WRONG-CODE", "AAAAA-AAAAA"} {
		rec := fx.post("/api/enroll/begin", map[string]string{"code": code, "label": "x"})
		if rec.Code != http.StatusForbidden {
			t.Fatalf("code %q: status %d", code, rec.Code)
		}
	}
	if fx.creds.Count() != 0 {
		t.Fatal("credential stored without a code")
	}
	issued, _, _ := fx.codes.Issue()
	fx.clock.Advance(11 * time.Minute)
	if rec := fx.post("/api/enroll/begin", map[string]string{"code": issued, "label": "x"}); rec.Code != http.StatusForbidden {
		t.Fatalf("expired code accepted: %d", rec.Code)
	}
	if rec := fx.post("/api/enroll/finish", []byte(`{}`)); rec.Code != http.StatusBadRequest {
		t.Fatalf("finish without a ceremony: %d", rec.Code)
	}
}

func TestEnrollRequiresAnAdmittedDevice(t *testing.T) {
	fx := newFixture(t)
	code, _, _ := fx.codes.Issue()
	rec := fx.post("/api/enroll/begin", map[string]string{"code": code, "label": "x"}, withNode(hostAddr))
	if rec.Code != http.StatusForbidden || !fx.codes.Valid(code) {
		t.Fatalf("host box status %d, code still valid %v", rec.Code, fx.codes.Valid(code))
	}
	unknown := fx.post("/api/enroll/begin", map[string]string{"code": code, "label": "x"}, withNode("100.64.9.9:1"))
	if unknown.Code != http.StatusForbidden {
		t.Fatalf("unknown node status %d", unknown.Code)
	}
}

func TestEnrollOptionsRequireUserVerification(t *testing.T) {
	fx := newFixture(t)
	code, _, _ := fx.codes.Issue()
	rec := fx.post("/api/enroll/begin", map[string]string{"code": code, "label": "x"})
	if rec.Code != http.StatusOK {
		t.Fatalf("begin %d %s", rec.Code, rec.Body)
	}
	body := rec.Body.String()
	containsAll(t, body, `"userVerification":"required"`, `"residentKey":"preferred"`, `"id":"`+testFQDN+`"`)
}

func TestEnrollRejectsAnAuthenticatorThatSkippedUserVerification(t *testing.T) {
	fx := newFixture(t)
	auth := newSoftAuthenticator(t)
	_, finish := fx.enroll(auth, phoneAddr, flagUP)
	if finish == nil || finish.Code == http.StatusOK {
		t.Fatalf("registration without UV was accepted: %v", finish)
	}
	if fx.creds.Count() != 0 {
		t.Fatal("credential stored without UV")
	}
}

func TestEnrollStoresCredentialOwnerOnlyAndCodeCannotBeReused(t *testing.T) {
	fx := newFixture(t)
	code, _, _ := fx.codes.Issue()
	auth := newSoftAuthenticator(t)
	begin := fx.post("/api/enroll/begin", map[string]string{"code": code, "label": "iPhone"})
	finish := fx.post("/api/enroll/finish", auth.register(t, begin.Body.Bytes(), flagUP|flagUV, testOrigin))
	if finish.Code != http.StatusOK {
		t.Fatalf("finish %d %s", finish.Code, finish.Body)
	}
	info, err := os.Stat(filepath.Join(fx.dir, "credentials.json"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("credentials file %v %v", info, err)
	}
	if fx.codes.Valid(code) {
		t.Fatal("code survived a successful enrollment")
	}
	again := fx.post("/api/enroll/begin", map[string]string{"code": code, "label": "again"})
	if again.Code != http.StatusForbidden {
		t.Fatalf("a used code started another enrollment: %d", again.Code)
	}
	reopened, err := openCredStore(filepath.Join(fx.dir, "credentials.json"), testOwner, fx.clock.Now)
	if err != nil || reopened.Count() != 1 {
		t.Fatalf("reload %v count %d", err, reopened.Count())
	}
}

func TestEnrollmentCodeGuessesAreRateLimitedPerNode(t *testing.T) {
	fx := newFixture(t)
	for i := 0; i < failureLimit; i++ {
		fx.post("/api/enroll/begin", map[string]string{"code": "WRONG-GUESS", "label": "x"})
	}
	code, _, _ := fx.codes.Issue()
	if rec := fx.post("/api/enroll/begin", map[string]string{"code": code, "label": "x"}); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("limited node status %d", rec.Code)
	}
	if rec := fx.post("/api/enroll/begin", map[string]string{"code": code, "label": "x"}, withNode(tabletAddr)); rec.Code != http.StatusOK {
		t.Fatalf("another node must not be limited: %d", rec.Code)
	}
}

func TestCredentialStoreRefusesALooseFile(t *testing.T) {
	dir := shortTempDir(t)
	path := filepath.Join(dir, "credentials.json")
	if err := os.WriteFile(path, []byte(`{"userHandle":"AAAA","credentials":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := openCredStore(path, testOwner, time.Now); err == nil {
		t.Fatal("a group/world readable credentials file must be refused")
	}
}

func TestAdminSocketRefusesAPathTooLongForAUnixSocket(t *testing.T) {
	fx := newFixture(t)
	api := &adminAPI{codes: fx.codes, creds: fx.creds, sessions: fx.sessions, terms: fx.app.terms, push: fx.push, origin: testOrigin, log: fx.app.log}
	long := filepath.Join(shortTempDir(t), strings.Repeat("d", maxSocketPath), "admin.sock")
	if err := serveAdmin(t.Context(), long, api); err == nil || !strings.Contains(err.Error(), "shorter BROKER_WEB_STATE") {
		t.Fatalf("err %v", err)
	}
}
