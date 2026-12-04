// Mode manager: normal / bypass (auto-expiring) / lockdown.
// Phase 6 adds an "autonomous" posture (read-only; writes queue) on top of this.
export type Mode = "normal" | "bypass" | "lockdown";

export class ModeManager {
  private mode: Mode = "normal";
  private expiry: number | null = null;
  private lockdownHooks: (() => void)[] = [];

  current(): Mode {
    if (this.mode === "bypass" && this.expiry && Date.now() > this.expiry) {
      this.mode = "normal";
      this.expiry = null;
    }
    return this.mode;
  }

  bypass(ms: number): void {
    this.mode = "bypass";
    this.expiry = Date.now() + ms;
  }

  lockdown(): void {
    this.mode = "lockdown";
    this.expiry = null;
    for (const fn of this.lockdownHooks) {
      try { fn(); } catch (err) { console.error("[modes] lockdown hook failed:", (err as Error)?.message ?? err); }
    }
  }

  /** Run when lockdown is entered — used to drop cached AWS credentials, so an
   *  emergency stop invalidates what is already minted, not just what is next. */
  onEnterLockdown(fn: () => void): void {
    this.lockdownHooks.push(fn);
  }

  revert(): void {
    this.mode = "normal";
    this.expiry = null;
  }

  /** expiresAt is epoch-ms (or null) so callers can compute remaining time. */
  status() {
    return { mode: this.current(), expiresAt: this.expiry };
  }
}
