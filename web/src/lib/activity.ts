// The activity log of one server (GET /servers/{id}/activity,
// internal/httpapi/activity.go).

export interface ActivityEntry {
  at: string;
  action: string;
  group: string;
  /** "" = the panel itself (schedules, sleep, crash restarts) */
  user_name: string;
  detail: string;
  cursor: string;
}

export interface ActivityPage {
  entries: ActivityEntry[];
  /** cursor for older entries; "" at the end */
  next: string;
  /** the filters this user has on this server */
  groups: string[];
}

export const GROUP_LABELS: Record<string, string> = {
  power: 'Power',
  lifecycle: 'Install',
  chat: 'Chat',
  console: 'Console',
  files: 'Files',
  config: 'Config',
  players: 'Players',
  plugins: 'Plugins',
  backups: 'Backups',
  schedules: 'Schedules',
  settings: 'Settings',
  access: 'Access',
};

const LABELS: Record<string, string> = {
  'server.start': 'Started the server',
  'server.stop': 'Stopped the server',
  'server.restart': 'Restarted the server',
  'server.kill': 'Killed the server',
  'server.wake': 'Woke the server',
  'server.sleep': 'Put the server to sleep',
  'server.crash_restart': 'Restarted after a crash',
  'server.crash_gave_up': 'Stopped restarting after crashes',
  'server.restart_canceled': 'Canceled a restart',
  'schedule.run': 'Ran a schedule',
  'server.created': 'Created the server',
  'server.imported': 'Imported the server',
  'server.reinstall': 'Reinstalled the server',
  'server.migrate': 'Started changing the software',
  'server.migrate.done': 'Changed the software',
  'server.migrate.failed': 'Changing the software failed',
  'server.migrate.rollback': 'Rolled back a software change',
  'server.chat': 'Sent chat',
  'server.command': 'Ran a command',
  'server.log_share': 'Shared the log',
  'file.write': 'Saved a file',
  'file.upload': 'Uploaded files',
  'server.limbo_structure': 'Changed the waiting room',
  'server.resource_pack': 'Set the resource pack',
  'server.resource_pack_removed': 'Removed the resource pack',
  'config.update': 'Changed the config',
  'coc.update': 'Changed the Code of Conduct',
  'addon.install': 'Installed a plugin',
  'addon.update': 'Updated a plugin',
  'addon.remove': 'Removed a plugin',
  'addon.disable': 'Turned off a plugin',
  'addon.enable': 'Turned on a plugin',
  'backup.created': 'Took a backup',
  'backup.uploaded': 'Uploaded a backup',
  'backup.restore': 'Restored a backup',
  'backup.downloaded': 'Downloaded a backup',
  'backup.deleted': 'Deleted a backup',
  'backup.note': 'Changed a backup note',
  'backup.options': 'Changed backup options',
  'schedule.created': 'Created a schedule',
  'schedule.updated': 'Changed a schedule',
  'schedule.deleted': 'Deleted a schedule',
  'server.updated': 'Changed settings',
  'server.disk_quota': 'Changed the disk quota',
  'server.crash_settings': 'Changed the crash settings',
  'server.plugin_ports': 'Changed plugin ports',
  'server.bedrock': 'Changed Bedrock settings',
  'server.access': 'Changed who has access',
  'server.clone': 'Cloned the server',
  'server.refresh': 'Refreshed the test copy',
  'server.move': 'Moved the server',
  'server.copy_unlinked': 'Unlinked the test copy',
  'share.created': 'Made a share code',
  'share.claimed': 'A panel added the share',
  'share.updated': 'Changed a share',
  'share.revoked': 'Ended a share',
  'sftp.login': 'Signed in over SFTP',
  'sftp.login_failed': 'Failed SFTP sign-in',
};

/** a readable label: known actions, then prefixes ("server.players.ban.add"), then the raw name */
export function actionLabel(action: string): string {
  if (LABELS[action]) return LABELS[action];
  const parts: Record<string, string> = {
    'server.players.': 'Players: ',
    'world.': 'Worlds: ',
    'database.': 'Database: ',
    'sftp.': 'SFTP: ',
    'share.': 'Sharing: ',
    'shared.': 'Sharing: ',
    'privacy.': 'Privacy: ',
  };
  for (const [p, label] of Object.entries(parts)) {
    if (action.startsWith(p)) return label + action.slice(p.length).replaceAll(/[._]/g, ' ');
  }
  return action;
}

export const activityPath = (serverID: string, group = '', before = '') => {
  const p = new URLSearchParams();
  if (group) p.set('group', group);
  if (before) p.set('before', before);
  const q = p.toString();
  return `/servers/${serverID}/activity` + (q ? '?' + q : '');
};
