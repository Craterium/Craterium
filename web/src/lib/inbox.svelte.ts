// The signed-in user's notification inbox, shared by the bell in the
// sidebar (desktop) and in the top bar (phones). Polls the unread count while
// at least one bell is mounted.
import { get, post } from './api.ts';
import type { InboxItem, InboxPage } from './notifications.ts';

const pollMs = 30_000;

class Inbox {
  unread = $state(0);
  items = $state<InboxItem[]>([]);
  more = $state(false);
  loading = $state(false);
  error = $state('');

  #users = 0;
  #timer: ReturnType<typeof setInterval> | undefined;

  #onFocus = () => {
    if (document.visibilityState === 'visible') this.refreshCount();
  };

  /** Called by each bell on mount; returns its cleanup. */
  attach(): () => void {
    if (this.#users++ === 0) {
      this.refreshCount();
      this.#timer = setInterval(() => document.visibilityState === 'visible' && this.refreshCount(), pollMs);
      document.addEventListener('visibilitychange', this.#onFocus);
    }
    return () => {
      if (--this.#users === 0) {
        clearInterval(this.#timer);
        document.removeEventListener('visibilitychange', this.#onFocus);
      }
    };
  }

  async refreshCount() {
    try {
      const r = await get<{ unread: number }>('/notifications/unread');
      // something new arrived: the open list is stale
      if (r.unread !== this.unread && this.items.length) this.load();
      this.unread = r.unread;
    } catch {
      // signed out or offline: the layout handles that
    }
  }

  async load() {
    this.loading = true;
    this.error = '';
    try {
      const p = await get<InboxPage>('/notifications?limit=20');
      this.items = p.items;
      this.unread = p.unread;
      this.more = p.more;
    } catch (e) {
      this.error = e instanceof Error ? e.message : String(e);
    } finally {
      this.loading = false;
    }
  }

  async loadMore() {
    const last = this.items.at(-1);
    if (!last) return;
    this.loading = true;
    try {
      const p = await get<InboxPage>('/notifications?limit=20&before=' + encodeURIComponent(last.id));
      this.items = [...this.items, ...p.items];
      this.more = p.more;
    } catch (e) {
      this.error = e instanceof Error ? e.message : String(e);
    } finally {
      this.loading = false;
    }
  }

  async markRead(ids: string[]) {
    const now = new Date().toISOString();
    this.items = this.items.map((i) => (ids.includes(i.id) && !i.read_at ? { ...i, read_at: now } : i));
    try {
      const r = await post<{ unread: number }>('/notifications/read', { ids });
      this.unread = r.unread;
    } catch {
      this.refreshCount();
    }
  }

  async markAllRead() {
    const now = new Date().toISOString();
    this.items = this.items.map((i) => (i.read_at ? i : { ...i, read_at: now }));
    try {
      const r = await post<{ unread: number }>('/notifications/read', { all: true });
      this.unread = r.unread;
    } catch {
      this.refreshCount();
    }
  }
}

export const inbox = new Inbox();
