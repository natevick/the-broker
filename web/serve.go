package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"
)

const terminalShutdownWait = 10 * time.Second

func serve(ctx context.Context, cfg Config, node Node, host HostIdentitySource, log *slog.Logger) error {
	if err := cfg.requireOwner(); err != nil {
		return err
	}
	if err := ensureStateDir(cfg.StateDir); err != nil {
		return err
	}
	hostID, err := host.HostIdentity(ctx)
	if err != nil {
		return fmt.Errorf("cannot read the host's tailnet identity from the system tailscaled: %w", err)
	}
	fqdn, err := node.Domain(ctx)
	if err != nil {
		return err
	}
	gate, err := newGate(node, cfg.Owner, hostID, node.SelfAddrs(), cfg.RefuseNodes, log)
	if err != nil {
		return err
	}
	gate.SetHostSource(host)
	clock := time.Now
	creds, err := openCredStore(cfg.credentialsPath(), cfg.Owner, clock)
	if err != nil {
		return err
	}
	pushStore, err := openPushStore(cfg.pushPath(), clock)
	if err != nil {
		return err
	}
	origin := "https://" + fqdn
	codes := newEnrollCodes(clock)
	sessions := newSessions(clock)
	broker := newBroker(unixDialer(cfg.ApproveSocket), clock, log)
	notifier, vapidPublic, err := setupPush(cfg, origin, pushStore, broker, creds, clock, log)
	if err != nil {
		return err
	}
	devices, deviceNotifier, err := setupDevices(cfg, broker, clock, log)
	if err != nil {
		return err
	}
	audit, err := openTerminalAudit(cfg.terminalAuditPath(), clock)
	if err != nil {
		return err
	}
	defer audit.Close()
	herdr := newHerdr(cfg.HerdrBin, cfg.HerdrMachines).WithAttachSSH(cfg.AttachSSH).WithMux(cfg.Mux, cfg.AttachRemoteBin)
	verifyMux(ctx, herdr, cfg, log)
	var notifyWaiting func(context.Context, string)
	if notifier != nil {
		notifyWaiting = notifier.NotifyWaiting
	}
	panes := newPanes(herdr, clock, log, notifyWaiting)
	advisor := newAdvisor(cfg.TypeSafeKey, nil, log)
	if advisor != nil {
		log.Info("the Jev advisor is enabled")
	}
	chat := setupChat(cfg, clock, log)
	app, err := newApp(AppDeps{
		Name: cfg.Name, Origin: origin, RPID: fqdn, Gate: gate, Creds: creds, Codes: codes,
		Sessions: sessions, Broker: broker, Push: pushStore, Notifier: notifier, VAPIDPub: vapidPublic,
		Herdr: herdr, Approval: cfg.ApprovalMachines, Agents: cfg.SessionAgents, Ask: cfg.Ask, Panes: panes, Audit: audit, Advisor: advisor, Chat: chat, Upload: setupUploads(cfg, chat), Devices: devices, DevicePush: deviceNotifier, Clock: clock, Log: log,
	})
	if err != nil {
		return err
	}
	defer func() {
		app.Close()
		app.terms.Wait(terminalShutdownWait)
		if chat != nil {
			chat.Wait(terminalShutdownWait)
		}
	}()
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	if err := serveAdmin(runCtx, cfg.adminSocket(), &adminAPI{codes: codes, creds: creds, sessions: sessions, terms: app.terms, push: pushStore, devices: devices, nodeAsks: app.nodeAsks, origin: origin, log: log}); err != nil {
		return err
	}
	ln, err := node.ListenTLS()
	if err != nil {
		return err
	}
	srv := &http.Server{
		Handler:           app.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    16 << 10,
	}
	srv.RegisterOnShutdown(app.Close)
	go broker.Run(runCtx)
	if notifier != nil {
		go notifier.Run(runCtx)
		go panes.Run(runCtx, panesPollInterval)
	}
	if deviceNotifier != nil {
		go deviceNotifier.Run(runCtx)
	}
	go gate.Run(runCtx, hostRefreshInterval)
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	log.Info("broker-web serving", "origin", origin, "owner", cfg.Owner)
	select {
	case <-ctx.Done():
	case err := <-errc:
		return err
	}
	app.Close()
	if !app.terms.Wait(terminalShutdownWait) {
		log.Error("terminal sessions did not end before shutdown")
	}
	if chat != nil && !chat.Wait(terminalShutdownWait) {
		log.Error("chat turns did not end before shutdown")
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return nil
}

func verifyMux(ctx context.Context, herdr *Herdr, cfg Config, log *slog.Logger) {
	if cfg.HerdrBinIgnored != "" {
		log.Info("BROKER_WEB_HERDR_BIN is ignored while BROKER_WEB_MUX=rex; the adapter comes from BROKER_WEB_REX_BIN", "ignored", cfg.HerdrBinIgnored, "binary", cfg.HerdrBin)
	}
	version, err := herdr.Version(ctx)
	switch {
	case err != nil:
		log.Warn(cfg.Mux+" is not usable; the Sessions tab will be empty", "binary", cfg.HerdrBin, "err", err.Error())
	case !herdr.VersionMatchesMux(version):
		log.Warn("BROKER_WEB_MUX="+cfg.Mux+" but the binary reports a different multiplexer; the Sessions tab is disabled", "binary", cfg.HerdrBin, "version", version)
		herdr.Disable(fmt.Errorf("%s binary mismatch", cfg.Mux))
	default:
		log.Info(cfg.Mux, "binary", cfg.HerdrBin, "version", version, "machines", cfg.HerdrMachines, "approval_machines", cfg.ApprovalMachines)
	}
}

func setupChat(cfg Config, clock func() time.Time, log *slog.Logger) *Chat {
	if cfg.ChatSSH == "" {
		return nil
	}
	store, err := openChatStore(cfg.chatDir(), clock)
	if err != nil {
		log.Error("chat is disabled because its store could not be opened", "dir", cfg.chatDir(), "err", err.Error())
		return nil
	}
	log.Info("chat is enabled", "ssh", cfg.ChatSSH, "claude", cfg.ChatClaude)
	return newChat(store, newSSHChatRunner(cfg.ChatSSH, cfg.ChatClaude).WithMux(cfg.Mux), clock, log)
}

func setupUploads(cfg Config, chat *Chat) *Uploads {
	if chat == nil {
		return nil
	}
	return newUploads(newSSHUploadRunner(cfg.ChatSSH))
}

func setupDevices(cfg Config, src PushSource, clock func() time.Time, log *slog.Logger) (*DeviceStore, *DeviceNotifier, error) {
	store, err := openDeviceStore(cfg.devicesPath(), clock)
	if err != nil {
		return nil, nil, err
	}
	if !cfg.APNs.enabled() {
		return store, nil, nil
	}
	sender, err := loadAPNs(cfg.APNs, newPushHTTPClient(), clock)
	if err != nil {
		return nil, nil, fmt.Errorf("BROKER_WEB_APNS_KEY: %w", err)
	}
	log.Info("native push is enabled", "topic", cfg.APNs.Topic, "devices", len(store.List()))
	notifier := newDeviceNotifier(store, sender, src, clock, log)
	notifier.UseAlertWatermark(cfg.nativeAlertMarkPath())
	return store, notifier, nil
}

func setupPush(cfg Config, defaultSubject string, store *PushStore, src PushSource, creds CredentialChecker, clock func() time.Time, log *slog.Logger) (*Notifier, string, error) {
	raw := cfg.VAPIDSubject
	if raw == "" {
		raw = defaultSubject
	}
	subject, err := parseVAPIDSubject(raw)
	if err != nil {
		log.Warn("push notifications are disabled", "reason", err.Error())
		return nil, "", nil
	}
	keys, err := loadVAPID(cfg.vapidPath())
	if err != nil {
		return nil, "", err
	}
	sender := webPushSender{keys: keys, subject: subject, client: newPushHTTPClient()}
	log.Info("push notifications are enabled")
	notifier := newNotifier(store, sender, src, creds, clock, log)
	notifier.UseAlertWatermark(cfg.alertMarkPath())
	return notifier, keys.Public, nil
}
