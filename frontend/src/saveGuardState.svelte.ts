// Saving config.yaml makes llama-swap reload, which stops every model and
// cuts off requests in progress with no error to the client. guardSave asks
// first when models are busy: save now, save once they're idle, or cancel.
// SaveGuard.svelte (mounted once in App) shows the question and the wait.
import { LanesService } from '../bindings/github.com/packstring/packstring';
import type { BusyModel } from '../bindings/github.com/packstring/packstring/models';

type Stage = 'ask' | 'waiting';

class Guard {
  stage = $state<Stage | null>(null);
  what = $state('');
  busy = $state<BusyModel[]>([]);
  private resolve: ((ok: boolean) => void) | null = null;
  private timer: ReturnType<typeof setInterval> | null = null;

  get requests() {
    return this.busy.reduce((n, b) => n + b.requests, 0);
  }

  /** Resolves true when the caller should save now, false if the user cancelled. */
  async check(what: string): Promise<boolean> {
    if (this.resolve) return false; // another save is already waiting
    let busy: BusyModel[] = [];
    try {
      busy = (await LanesService.Busy()) ?? [];
    } catch {
      return true; // can't tell: don't block saving
    }
    if (!busy.length) return true;
    this.what = what;
    this.busy = busy;
    this.stage = 'ask';
    return new Promise((r) => (this.resolve = r));
  }

  now() {
    this.finish(true);
  }

  cancel() {
    this.finish(false);
  }

  whenIdle() {
    this.stage = 'waiting';
    this.timer = setInterval(async () => {
      try {
        this.busy = (await LanesService.Busy()) ?? [];
      } catch {
        return;
      }
      if (!this.busy.length) this.finish(true);
    }, 1000);
  }

  private finish(ok: boolean) {
    if (this.timer) clearInterval(this.timer);
    this.timer = null;
    this.stage = null;
    const r = this.resolve;
    this.resolve = null;
    r?.(ok);
  }
}

export const saveGuard = new Guard();

/** Call before anything that saves config.yaml; save only if it returns true. */
export const guardSave = (what: string) => saveGuard.check(what);
