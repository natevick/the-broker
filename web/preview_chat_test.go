//go:build preview

package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	previewInputURL   = "/__preview/input"
	previewNoChatsURL = "/__preview/nochats"
	previewChatEnv    = "BROKER_WEB_PREVIEW_CHAT"
)

const previewLongAnswer = "## Root cause\n\n" +
	"The 5xx spike on `checkout-api` started at **14:02 UTC**, four minutes after deploy 4812 went out. One pod (`checkout-api-7d9f-x2kqp`) serves almost all of the errors.\n\n" +
	"### What I checked\n\n" +
	"1. Pod restarts and image digests across the deployment\n" +
	"2. The `payments` client timeout and pool settings\n" +
	"3. Error rate per pod over the last hour\n\n" +
	"| Pod | Image digest | Restarts | 5xx rate | p95 latency |\n" +
	"|-----|--------------|---------:|---------:|------------:|\n" +
	"| checkout-api-7d9f-x2kqp | sha256:9f2c41ab...e41a | 4 | 41.2% | 2.4 s |\n" +
	"| checkout-api-7d9f-m8vzr | sha256:b17d90c2...0c93 | 0 | 0.1% | 380 ms |\n" +
	"| checkout-api-7d9f-t5nlw | sha256:b17d90c2...0c93 | 0 | 0.0% | 352 ms |\n\n" +
	"The bad pod pulled a different digest of the same tag, so it runs the old connection pool settings:\n\n" +
	"```ruby\n" +
	"# config/initializers/payments.rb\n" +
	"Payments::Client.configure do |c|\n" +
	"  c.timeout   = ENV.fetch(\"PAYMENTS_TIMEOUT\", \"2\").to_f\n" +
	"  c.pool_size = ENV.fetch(\"PAYMENTS_POOL\", \"5\").to_i\n" +
	"end\n" +
	"```\n\n" +
	"> The tag `staging-latest` is mutable, so a pod that restarts can pick up a different build.\n\n" +
	"### Fix\n\n" +
	"Restart the one pod so it pulls the pinned digest:\n\n" +
	"```sh\n" +
	"kubectl --context staging-eu --namespace payments-api delete pod checkout-api-7d9f-x2kqp --wait=true --timeout=300s --grace-period=30\n" +
	"```\n\n" +
	"- Pin the image by digest in `deploy/overlays/staging/api-deployment.yaml`\n" +
	"- Add an alert on per-pod 5xx rate\n" +
	"- Stop deploying `staging-latest` to prod-like clusters\n"

type previewChatRunner struct {
	mu   sync.Mutex
	hold string
}

func (r *previewChatRunner) setHold(id string) {
	r.mu.Lock()
	r.hold = id
	r.mu.Unlock()
}

func (r *previewChatRunner) Kill(ctx context.Context, sessionID string) error { return nil }

func (r *previewChatRunner) Run(ctx context.Context, spec ChatSpec, out io.Writer) (string, error) {
	r.mu.Lock()
	hold := r.hold
	r.mu.Unlock()
	if spec.SessionID != hold {
		io.WriteString(out, initLine()+assistantLine(textBlock("Got it. I will look into that and report back."))+resultLine("Got it. I will look into that and report back.", false))
		return "", nil
	}
	io.WriteString(out, initLine())
	io.WriteString(out, assistantLine(toolBlock("Bash", map[string]any{"command": "kubectl --context staging-eu get pods -n payments-api -o wide"})))
	io.WriteString(out, assistantLine(toolBlock("Read", map[string]any{"file_path": "deploy/overlays/staging/api-deployment.yaml"})))
	io.WriteString(out, assistantLine(toolBlock("Grep", map[string]any{"pattern": "image:"})))
	io.WriteString(out, deltaLine("The rollout is **in progress**. Two of three pods are on the new image;"))
	io.WriteString(out, deltaLine(" the third is still pulling `registry.example.test/acme/checkout-api`."))
	<-ctx.Done()
	return "", ctx.Err()
}

func previewUpload(ctx context.Context, rel string, size int64, body io.Reader) (string, string, error) {
	_, _ = io.Copy(io.Discard, body)
	switch {
	case strings.Contains(rel, "slow"):
		<-ctx.Done()
		return "", "", ctx.Err()
	case strings.Contains(rel, "fail"):
		return "", "scp: web-uploads: No space left on device", errors.New("exit status 1")
	}
	return "/home/agent/" + rel + "\n", "", nil
}

type previewChats struct {
	store  *ChatStore
	chat   *Chat
	runner *previewChatRunner
}

func newPreviewChats(fx *fixture, d *AppDeps, dir string) (*previewChats, error) {
	store, err := openChatStore(dir, fx.clock.Now)
	if err != nil {
		return nil, err
	}
	pc := &previewChats{store: store, runner: &previewChatRunner{}}
	pc.chat = newChat(store, pc.runner, fx.clock.Now, d.Log)
	d.Chat = pc.chat
	d.Upload = newUploads(&fakeUploadRunner{script: previewUpload})
	return pc, nil
}

func (pc *previewChats) seed(now time.Time, cred string) error {
	att := func(name, typ string, size int64) ChatAttachment {
		return ChatAttachment{Path: "/home/agent/web-uploads/20261109/ab12cd34-" + name, Name: name, Size: size, Type: typ}
	}
	add := func(ago time.Duration, msgs ...ChatMessage) (string, error) {
		info, err := pc.store.Create()
		if err != nil {
			return "", err
		}
		for i, m := range msgs {
			m.At = now.Add(-ago + time.Duration(i)*time.Minute)
			if err := pc.store.Append(info.ID, m); err != nil {
				return "", err
			}
		}
		if err := pc.store.MarkStarted(info.ID); err != nil {
			return "", err
		}
		pc.store.mu.Lock()
		defer pc.store.mu.Unlock()
		if i := pc.store.findLocked(info.ID); i >= 0 {
			pc.store.chats[i].UpdatedAt = now.Add(-ago)
		}
		return info.ID, pc.store.saveLocked()
	}
	user := func(text string, atts ...ChatAttachment) ChatMessage {
		return ChatMessage{Role: chatRoleUser, Text: text, Attachments: atts}
	}
	steps := []ChatActivity{
		{Tool: "Bash", Summary: "kubectl --context staging-eu get pods -n payments-api -o wide"},
		{Tool: "Read", Summary: "deploy/overlays/staging/api-deployment.yaml"},
		{Tool: "Grep", Summary: "PAYMENTS_TIMEOUT"},
	}
	old := []struct {
		ago   time.Duration
		title string
		reply string
	}{
		{70 * time.Minute, "Draft the release notes for v2.14", "Here is a draft. Highlights: refresh-token rotation, faster invoice export, and 14 fixes."},
		{27 * time.Hour, "What is in the audit log for session z5w1c6hb?", "Six commands, all allowed. The last was `terraform plan -out=tfplan`."},
		{3 * 24 * time.Hour, "A very long chat title that keeps going to check how the list truncates the text of a row on a narrow phone screen", "Truncated in the list, full in the header."},
	}
	for _, o := range old {
		if _, err := add(o.ago, user(o.title), ChatMessage{Role: chatRoleAgent, Text: o.reply}); err != nil {
			return err
		}
	}
	if _, err := add(3*time.Hour, user("Summarise yesterday's Honeybadger faults for acme-billing"), ChatMessage{Role: chatRoleAgent, Activities: steps[:2], Error: "agent took longer than 30 minutes"}); err != nil {
		return err
	}
	if _, err := add(25*time.Minute, user("Here is the failing build and the incident write-up. Which job broke first?",
		att("ci-failure-screenshot.png", "image/png", 412345),
		att("incident-2026-11-04-checkout-latency-postmortem-draft-v3-final.pdf", "application/pdf", 2516582),
		att("rspec-output.txt", "text/plain", 18211)),
		ChatMessage{Role: chatRoleAgent, Text: "The `lint` job failed first, at 14:01. The `rspec` failures after it are a consequence: the same missing fixture.\n\n- Fix the fixture path in `spec/support/payments.rb`\n- Re-run `rspec spec/requests`"}); err != nil {
		return err
	}
	if _, err := add(8*time.Minute, user("Why did checkout 5xx start after deploy 4812?"), ChatMessage{Role: chatRoleAgent, Text: previewLongAnswer, Activities: steps, DurationMs: 48000}); err != nil {
		return err
	}
	running, err := add(2 * time.Hour)
	if err != nil {
		return err
	}
	pc.runner.setHold(running)
	return pc.chat.Send(running, "Roll staging to the new image and tell me when all three pods are ready.", cred, nil)
}

func (ps *previewServer) input(w http.ResponseWriter, r *http.Request) {
	c, err := r.Cookie(sessionCookie)
	if err != nil || !ps.fx.sessions.GrantInput(c.Value, previewNodeID) {
		http.Error(w, "no session", http.StatusUnauthorized)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (ps *previewServer) noChats(w http.ResponseWriter, r *http.Request) {
	if ps.chats == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	for _, id := range ps.chats.chat.Running() {
		_ = ps.chats.chat.Stop(id)
	}
	deadline := time.Now().Add(3 * time.Second)
	for _, c := range ps.chats.chat.List() {
		for ps.chats.chat.Delete(c.ID) != nil && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}
