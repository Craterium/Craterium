// App-wide state: instance info and the signed-in user.

import { ApiError, get, type Instance, type Me } from './api.ts';

class Session {
  instance = $state<Instance | null>(null);
  me = $state<Me | null>(null);
  loaded = $state(false);

  get isAdmin() {
    return this.me?.user.role === 'admin';
  }

  /** admins and operators: power, console, files, backups, schedules */
  get canOperate() {
    const r = this.me?.user.role;
    return r === 'admin' || r === 'operator';
  }

  async refresh() {
    this.instance = await get<Instance>('/instance');
    try {
      this.me = await get<Me>('/auth/me');
    } catch (e) {
      if (e instanceof ApiError && e.status === 401) this.me = null;
      else throw e;
    }
    this.loaded = true;
  }
}

export const session = new Session();

// ---- theme: system by default, user choice kept in localStorage ----

export type Theme = 'system' | 'dark' | 'light';

export function currentTheme(): Theme {
  const t = localStorage.getItem('crt-theme');
  return t === 'dark' || t === 'light' ? t : 'system';
}

export function applyTheme(t: Theme) {
  if (t === 'system') {
    localStorage.removeItem('crt-theme');
    delete document.documentElement.dataset.theme;
  } else {
    localStorage.setItem('crt-theme', t);
    document.documentElement.dataset.theme = t;
  }
}
