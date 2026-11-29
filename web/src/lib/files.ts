// Files, config and Code of Conduct API for one server.

import { ApiError, get, post, put } from './api.ts';

export interface FileEntry {
  name: string;
  path: string;
  type: 'dir' | 'file' | 'symlink';
  size: number;
  mod_time: string;
}

export interface Listing {
  path: string;
  entries: FileEntry[];
  can_write: boolean;
  /** an operator on a native server: files are admin-only (see nativeFilesAdminOnly) */
  native_locked?: boolean;
}

export interface TextFile {
  entry: FileEntry;
  content: string;
  sha256: string;
  can_write: boolean;
}

export interface ConfigListed {
  path: string;
  title: string;
  format: 'properties' | 'yaml' | 'toml';
  curated: boolean;
  enhanced: boolean;
  plugin: boolean;
}

export interface ConfigField {
  key: string;
  label: string;
  help?: string;
  type: 'bool' | 'int' | 'float' | 'string' | 'enum';
  widget?: 'slider' | 'motd' | 'secret' | string;
  options?: { value: string; label: string }[];
  min?: number;
  max?: number;
  step?: number;
  managed?: boolean;
  value: unknown;
}

export interface ConfigSection {
  title: string;
  fields: ConfigField[];
}

export interface ConfigDoc {
  path: string;
  format: string;
  title: string;
  description?: string;
  curated: boolean;
  enhanced: boolean;
  sections: ConfigSection[];
  other: ConfigSection[];
}

export interface CoC {
  supported: boolean;
  enabled: boolean;
  languages: Record<string, string>;
  can_write: boolean;
}

const q = (p: string) => encodeURIComponent(p);

export const files = (id: string) => {
  const base = `/servers/${id}`;
  return {
    list: (path: string) => get<Listing>(`${base}/files?path=${q(path)}`),
    read: (path: string) => get<TextFile>(`${base}/files/content?path=${q(path)}`),
    write: (path: string, content: string, base_sha256?: string) =>
      put<{ sha256: string }>(`${base}/files/content`, { path, content, base_sha256 }),
    search: (query: string) => get<{ entries: FileEntry[]; truncated: boolean }>(`${base}/files/search?q=${q(query)}`),
    mkdir: (path: string) => post(`${base}/files/mkdir`, { path }),
    create: (path: string) => post(`${base}/files/create`, { path }),
    rename: (path: string, to: string) => post(`${base}/files/rename`, { path, to }),
    remove: (paths: string[]) => post(`${base}/files/delete`, { paths }),
    extract: (path: string, to: string) => post<{ files: number }>(`${base}/files/extract`, { path, to }),
    compress: (paths: string[], to: string) => post(`${base}/files/compress`, { paths, to }),
    downloadURL: (paths: string[]) => `/api/v1${base}/files/download?` + paths.map((p) => 'path=' + q(p)).join('&'),
    upload: (path: string, file: Blob, onprogress?: (loaded: number, total: number) => void, signal?: AbortSignal) =>
      upload(`/api/v1${base}/files/upload?path=${q(path)}`, file, onprogress, signal),

    configList: () => get<{ files: ConfigListed[]; can_write: boolean }>(`${base}/config`),
    configDoc: (path: string) => get<{ doc: ConfigDoc; sha256: string; can_write: boolean }>(`${base}/config/doc?path=${q(path)}`),
    configSave: (path: string, values: Record<string, unknown>) =>
      put<{ doc: ConfigDoc; sha256: string }>(`${base}/config/doc`, { path, values }),

    coc: () => get<CoC>(`${base}/coc`),
    cocSave: (enabled: boolean, languages: Record<string, string>) => put<CoC>(`${base}/coc`, { enabled, languages }),
  };
};

// upload streams one file as the raw request body. fetch has no upload progress,
// so this uses XMLHttpRequest.
function upload(url: string, file: Blob, onprogress?: (loaded: number, total: number) => void, signal?: AbortSignal) {
  return new Promise<void>((resolve, reject) => {
    const xhr = new XMLHttpRequest();
    xhr.open('POST', url);
    xhr.setRequestHeader('Content-Type', 'application/octet-stream');
    xhr.setRequestHeader('Accept', 'application/json');
    xhr.upload.onprogress = (e) => onprogress?.(e.loaded, e.lengthComputable ? e.total : file.size);
    xhr.onload = () => {
      if (xhr.status >= 200 && xhr.status < 300) return resolve();
      let detail = `Upload failed (${xhr.status}).`;
      try {
        detail = JSON.parse(xhr.responseText).detail ?? detail;
      } catch {
        // not JSON
      }
      reject(new ApiError(xhr.status, detail));
    };
    xhr.onerror = () => reject(new ApiError(0, 'The upload was interrupted.'));
    xhr.onabort = () => reject(new ApiError(0, 'Upload cancelled.'));
    signal?.addEventListener('abort', () => xhr.abort());
    xhr.send(file);
  });
}

export const isArchive = (name: string) => /\.(zip|mrpack|tar|tar\.gz|tgz|tar\.zst|tzst)$/i.test(name);

// languageOf picks the Monaco language for a file name.
export function languageOf(name: string): string {
  const n = name.toLowerCase();
  if (/\.(ya?ml)$/.test(n)) return 'yaml';
  if (/\.(json|mcmeta|json5)$/.test(n)) return 'json';
  if (/\.toml$/.test(n)) return 'toml';
  if (/\.(properties|ini|cfg|conf)$/.test(n)) return 'ini';
  if (/\.(sh|bash)$/.test(n) || n === 'start.sh') return 'shell';
  return 'plaintext';
}

export function joinPath(dir: string, name: string): string {
  return dir === '.' || dir === '' ? name : `${dir}/${name}`;
}

export function parentOf(p: string): string {
  const i = p.lastIndexOf('/');
  return i < 0 ? '.' : p.slice(0, i);
}
