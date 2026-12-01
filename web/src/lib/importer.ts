// Importing existing servers: from Crafty Controller, a folder on the panel
// host, or a zip. Mirrors pkg/importer and internal/httpapi/import.go.

import { ApiError } from './api.ts';

/** A server folder found on the panel host (or in an uploaded zip). */
export interface Candidate {
  /** folder on the panel host; "" for uploads */
  path: string;
  upload_id?: string;
  name: string;
  /** Craterium API software id, "" when unknown */
  software: string;
  kind: 'server' | 'proxy';
  /** Minecraft version (the proxy's own version for proxies), "" when unknown */
  version: string;
  /** loader or build version, e.g. Forge 47.3.0 */
  loader?: string;
  /** the jar it starts with, or "" when it starts from a Forge/NeoForge args file */
  jar: string;
  args_file?: string;
  /** jars in the server's top folder */
  jars: string[];
  java_major: number;
  size: number;
  files: number;
  /** the size count stopped early */
  size_partial: boolean;
  port: number;
  /** from Crafty's start command (-Xmx), 0 = unknown */
  memory_mb: number;
  /** its world is locked by a running server: import is refused */
  running: boolean;
  /** softer signs that it runs; the import needs a confirmation */
  maybe_running: string[];
  /** how the software and version were found */
  evidence: string[];
  warnings: string[];
  /** why it cannot be imported at all */
  problem?: string;
  crafty_id?: string;
  crafty_type?: string;
  crafty_root?: string;
}

export interface CraftyInstall {
  root: string;
  /** the database that was read; "" when the folders were scanned */
  db: string;
  servers: Candidate[];
  error?: string;
}

export interface ImportOverview {
  /** the panel runs in a container and sees only mounted folders */
  in_container: boolean;
  /** folders install.sh mounted for imports */
  import_dirs: string[];
  /** false: no local node to import into */
  local: boolean;
  local_node_id: string;
  crafty: CraftyInstall[];
  searched: string[];
  max_zip: number;
}

export interface ScanResult {
  kind: 'crafty' | 'server' | 'folder';
  path: string;
  crafty?: CraftyInstall;
  servers: Candidate[];
}

export interface UploadResult {
  upload_id: string;
  server: Candidate;
  skipped: string[];
  skipped_count: number;
}

export interface ImportRequest {
  path?: string;
  upload_id?: string;
  crafty_id?: string;
  name: string;
  node_id: string;
  runtime: 'docker' | 'native';
  software: string;
  version: string;
  memory_mb: number;
  hostname: string;
  cpu_limit: number;
  /** jar to start ("" = the args file); ignored with fresh */
  jar: string;
  /** download a fresh jar of software/version instead of keeping the server's own */
  fresh: boolean;
  accept_eula: boolean;
  /** the admin checked that the source is stopped */
  confirm_stopped: boolean;
}

/** Softwares the import form offers; the detected one is added when missing. */
export const softwares: { id: string; name: string; kind: 'server' | 'proxy' }[] = [
  { id: 'vanilla', name: 'Vanilla', kind: 'server' },
  { id: 'paper', name: 'Paper', kind: 'server' },
  { id: 'purpur', name: 'Purpur', kind: 'server' },
  { id: 'folia', name: 'Folia', kind: 'server' },
  { id: 'spigot', name: 'Spigot', kind: 'server' },
  { id: 'craftbukkit', name: 'CraftBukkit', kind: 'server' },
  { id: 'fabric', name: 'Fabric', kind: 'server' },
  { id: 'quilt', name: 'Quilt', kind: 'server' },
  { id: 'forge', name: 'Forge', kind: 'server' },
  { id: 'neoforge', name: 'NeoForge', kind: 'server' },
  { id: 'velocity', name: 'Velocity', kind: 'proxy' },
  { id: 'waterfall', name: 'Waterfall', kind: 'proxy' },
  { id: 'bungeecord', name: 'BungeeCord', kind: 'proxy' },
];

export const softwareName = (id: string) => softwares.find((s) => s.id === id)?.name ?? (id || 'Unknown');

/**
 * Uploads a zip with progress (fetch cannot report upload progress). Resolves
 * with the unpacked server; rejects with an ApiError like the api helpers.
 */
export function uploadZip(file: File, onProgress: (sent: number, total: number) => void, signal?: AbortSignal): Promise<UploadResult> {
  return new Promise((resolve, reject) => {
    const xhr = new XMLHttpRequest();
    xhr.open('POST', '/api/v1/import/upload?name=' + encodeURIComponent(file.name));
    xhr.setRequestHeader('Content-Type', 'application/octet-stream');
    xhr.setRequestHeader('Accept', 'application/json');
    xhr.withCredentials = true;
    xhr.upload.onprogress = (e) => onProgress(e.loaded, e.lengthComputable ? e.total : file.size);
    xhr.onload = () => {
      let data: any;
      try {
        data = JSON.parse(xhr.responseText);
      } catch {
        // not JSON
      }
      if (xhr.status >= 200 && xhr.status < 300) resolve(data as UploadResult);
      else reject(new ApiError(xhr.status, data?.detail ?? `Upload failed (${xhr.status}).`));
    };
    xhr.onerror = () => reject(new ApiError(0, 'The upload was interrupted. Is the panel running?'));
    xhr.onabort = () => reject(new ApiError(0, 'Upload cancelled.'));
    signal?.addEventListener('abort', () => xhr.abort());
    xhr.send(file);
  });
}
