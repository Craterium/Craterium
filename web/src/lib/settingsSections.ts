// The sections of the Settings page and the words that find them. Search
// matches every word typed against a section's label, its field names and
// its keywords, so "s3", "time zone" or "webhook" lead to the right place.

export interface SettingsSection {
  id: string;
  label: string;
  icon: string;
  /** one line under the label in the list */
  blurb: string;
  /** field names and other words people search for */
  keywords: string[];
  /** a page of its own: search lists it as a link */
  href?: string;
}

export const SETTINGS_SECTIONS: SettingsSection[] = [
  {
    id: 'general',
    label: 'General',
    icon: 'flag',
    blurb: 'Panel name and address',
    keywords: ['panel name', 'instance name', 'panel url', 'public url', 'address', 'domain', 'passkeys host'],
  },
  {
    id: 'updates',
    label: 'Updates',
    icon: 'download',
    blurb: 'Panel and agent updates',
    keywords: ['update', 'upgrade', 'release', 'version', 'agent update', 'check for updates', 'auto update', 'signature'],
  },
  {
    id: 'software',
    label: 'Software source',
    icon: 'package',
    blurb: 'Where server jars come from',
    keywords: ['craterium api', 'api url', 'downloads', 'jars', 'paper', 'purpur', 'fabric', 'self-hosted api', 'public instance'],
  },
  {
    id: 'signin',
    label: 'Sign-in',
    icon: 'login',
    blurb: 'Single sign-on: OIDC and LDAP',
    keywords: ['sso', 'single sign-on', 'oidc', 'openid', 'oauth', 'authentik', 'authelia', 'keycloak', 'ldap', 'active directory', 'lldap', 'groups', 'login', 'password sign-in', 'auto-create', 'two-factor'],
  },
  {
    id: 'notifications',
    label: 'Notifications',
    icon: 'bell',
    blurb: 'Discord, webhooks, ntfy, email, Pushover',
    keywords: ['discord', 'webhook', 'ntfy', 'email', 'smtp', 'pushover', 'alerts', 'channels', 'inbox', 'crash alert', 'burst', 'hmac'],
  },
  {
    id: 'bedrock',
    label: 'Bedrock (Geyser)',
    icon: 'phone',
    blurb: 'Let Bedrock players join',
    keywords: ['geyser', 'floodgate', 'bedrock', 'mobile', 'console players', 'xbox', 'playstation', 'switch', 'udp port', '19132', 'webrtc'],
  },
  {
    id: 'database',
    label: 'Database',
    icon: 'database',
    blurb: 'phpMyAdmin for server databases',
    keywords: ['phpmyadmin', 'mariadb', 'mysql', 'sql', 'database'],
  },
  {
    id: 'backups',
    label: 'Backups',
    icon: 'backup',
    blurb: 'Retention, S3 and schedule time zone',
    keywords: ['backups per server', 'retention', 'time zone', 'timezone', 'schedule', 's3', 'minio', 'garage', 'b2', 'r2', 'bucket', 'endpoint', 'access key', 'secret key', 'path style', 'orphaned', 'orphans', 'keep local'],
  },
  {
    id: 'warnings',
    label: 'Warnings in game',
    icon: 'broadcast',
    blurb: 'What players see before a restart or stop',
    keywords: ['restart message', 'stop message', 'countdown', 'warning', 'warn players', 'tellraw', 'say', 'announcement', 'broadcast', 'before a restart', 'before a stop'],
  },
  {
    id: 'files',
    label: 'Secret files',
    icon: 'lock',
    blurb: 'Files hidden from users without Secrets',
    keywords: ['secrets', 'passwords', 'tokens', 'keys', 'hidden files', 'masked', 'patterns', 'forwarding secret', 'viewer'],
  },
  {
    id: 'protection',
    label: 'Bot protection',
    icon: 'shield',
    blurb: 'Join limits and under attack mode (Network page)',
    keywords: ['bot', 'bots', 'attack', 'under attack', 'ddos', 'flood', 'join limit', 'rate limit', 'known players', 'antibot', 'proxy'],
    href: '/network',
  },
  {
    id: 'users',
    label: 'Users',
    icon: 'users',
    blurb: 'Accounts, roles and server access',
    keywords: ['user', 'account', 'role', 'admin', 'operator', 'viewer', 'invite', 'permissions', 'restricted'],
    href: '/users',
  },
  {
    id: 'privacy',
    label: 'Privacy',
    icon: 'shield',
    blurb: 'Retention and player data (GDPR)',
    keywords: ['gdpr', 'retention', 'audit log', 'purge', 'player data', 'export', 'erase', 'delete player', 'known players', 'play sessions'],
    href: '/privacy',
  },
  {
    id: 'nodes',
    label: 'Nodes',
    icon: 'nodes',
    blurb: 'Machines that run servers',
    keywords: ['node', 'agent', 'machine', 'host', 'token', 'remote'],
    href: '/nodes',
  },
];

const norm = (s: string) => s.toLowerCase().normalize('NFKD').replace(/[̀-ͯ]/g, '');

/** how well a section matches query: 0 = not at all; higher is better */
export function scoreSection(sec: SettingsSection, query: string): number {
  const words = norm(query).split(/\s+/).filter(Boolean);
  if (!words.length) return 1;
  const label = norm(sec.label);
  const hay = [label, norm(sec.blurb), ...sec.keywords.map(norm)].join(' | ');
  let score = 0;
  for (const w of words) {
    if (!hay.includes(w)) return 0;
    score += label.includes(w) ? 3 : 1;
  }
  return score;
}

/** sections matching query, best first; the page's own order on ties */
export function searchSections(query: string, sections = SETTINGS_SECTIONS): SettingsSection[] {
  return sections
    .map((s, i) => ({ s, i, score: scoreSection(s, query) }))
    .filter((x) => x.score > 0)
    .sort((a, b) => b.score - a.score || a.i - b.i)
    .map((x) => x.s);
}

/** the section a URL hash points at ("#backups"), or the first one */
export function sectionFromHash(hash: string, sections = SETTINGS_SECTIONS): string {
  const id = hash.replace(/^#/, '');
  return sections.find((s) => s.id === id && !s.href)?.id ?? sections[0].id;
}
