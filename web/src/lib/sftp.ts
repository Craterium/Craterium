// SFTP per server (GET/PUT /servers/{id}/sftp, POST .../sftp/password,
// PUT .../sftp/keys). Each server has a login of its own; the password is
// only in the answer that created it.

export interface SftpKey {
  type: string;
  fingerprint: string;
  comment?: string;
}

export interface ServerSftp {
  /** the panel's SFTP server runs ([sftp] enabled in the config) */
  available: boolean;
  /** this user may turn SFTP on and change the login */
  can_manage: boolean;
  /** why not, for operators on native servers */
  reason?: string;
  /** the server's node can serve SFTP (remote: an agent with SFTP support) */
  node_supported: boolean;
  node_note?: string;
  enabled: boolean;
  username?: string;
  has_password: boolean;
  host?: string;
  /** host comes from sftp.public_host, not the panel's own address */
  host_set?: boolean;
  port?: number;
  fingerprint?: string;
  host_key?: string;
  keys: SftpKey[];
  authorized_keys: string;
  sessions: number;
  /** only right after it was created */
  password?: string;
}

/** the command line for OpenSSH's sftp client */
export function sftpCommand(s: ServerSftp): string {
  const port = s.port && s.port !== 22 ? `-P ${s.port} ` : '';
  return `sftp ${port}${s.username}@${s.host}`;
}

/** an sftp:// URL, which FileZilla and WinSCP accept in their host field */
export function sftpURL(s: ServerSftp): string {
  const host = s.host?.includes(':') ? `[${s.host}]` : s.host;
  return `sftp://${s.username}@${host}${s.port && s.port !== 22 ? ':' + s.port : ''}`;
}
