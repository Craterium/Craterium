// Chunked uploads (internal/httpapi/uploads.go). A reverse proxy such as
// Cloudflare limits how big one request may be, so a file goes up in parts of
// 10 MB, several at once (faster on most connections), and a part that fails
// is sent again. The upload endpoint then gets ?upload=<id> instead of a body.

import { ApiError, del, post } from './api.ts';

/** parts sent at the same time */
const PARALLEL = 4;
/** attempts per part before the upload fails */
const ATTEMPTS = 5;

export type Progress = (loaded: number, total: number) => void;

interface Started {
  id: string;
  chunk_size: number;
  chunks: number;
}

/**
 * Uploads file to url (an upload endpoint with its own query, e.g.
 * /api/v1/servers/x/files/upload?path=a.jar) and resolves with the
 * endpoint's JSON answer (undefined when it has none).
 */
export async function uploadFile<T = unknown>(url: string, file: Blob, onprogress?: Progress, signal?: AbortSignal): Promise<T> {
  if (signal?.aborted) throw new ApiError(0, 'Upload cancelled.');
  const s = await post<Started>('/uploads', { size: file.size });
  const loaded = new Array<number>(s.chunks).fill(0);
  const sent = () => loaded.reduce((a, b) => a + b, 0);
  const report = () => onprogress?.(Math.min(file.size, sent()), file.size);
  const inner = new AbortController();
  const stop = () => inner.abort();
  signal?.addEventListener('abort', stop);
  try {
    let next = 0;
    const worker = async () => {
      while (next < s.chunks) {
        const i = next++;
        const part = file.slice(i * s.chunk_size, Math.min(file.size, (i + 1) * s.chunk_size));
        await sendPart(
          `/api/v1/uploads/${s.id}?chunk=${i}`,
          part,
          (n) => {
            loaded[i] = n;
            report();
          },
          inner.signal,
        );
      }
    };
    // one failing part ends the others too
    await Promise.all(
      Array.from({ length: Math.min(PARALLEL, s.chunks) }, () =>
        worker().catch((e) => {
          inner.abort();
          throw e;
        }),
      ),
    );
    report();
    return await finish<T>(url + (url.includes('?') ? '&' : '?') + 'upload=' + encodeURIComponent(s.id), inner.signal);
  } catch (e) {
    del(`/uploads/${s.id}`).catch(() => {});
    throw signal?.aborted ? new ApiError(0, 'Upload cancelled.') : e;
  } finally {
    signal?.removeEventListener('abort', stop);
  }
}

const retryable = (status: number) => status === 0 || status === 408 || status === 429 || status >= 500;

async function sendPart(url: string, part: Blob, onprogress: (n: number) => void, signal: AbortSignal) {
  for (let attempt = 1; ; attempt++) {
    try {
      await xhr('PUT', url, part, (n) => onprogress(n), signal);
      onprogress(part.size);
      return;
    } catch (e) {
      onprogress(0);
      const status = e instanceof ApiError ? e.status : 0;
      if (signal.aborted || attempt >= ATTEMPTS || !retryable(status)) throw e;
      await new Promise((r) => setTimeout(r, 500 * 2 ** attempt));
    }
  }
}

async function finish<T>(url: string, signal: AbortSignal): Promise<T> {
  // putting the file in place can take a while (a remote node, a big zip); a
  // dropped connection is not retried: the upload is used up once it started
  const text = await xhr('POST', url, null, undefined, signal);
  try {
    return (text ? JSON.parse(text) : undefined) as T;
  } catch {
    return undefined as T;
  }
}

/** XMLHttpRequest, for upload progress (fetch has none); resolves with the body */
function xhr(method: string, url: string, body: Blob | null, onprogress: ((n: number) => void) | undefined, signal: AbortSignal) {
  return new Promise<string>((resolve, reject) => {
    const x = new XMLHttpRequest();
    x.open(method, url);
    x.setRequestHeader('Content-Type', 'application/octet-stream');
    x.setRequestHeader('Accept', 'application/json');
    if (onprogress) x.upload.onprogress = (e) => onprogress(e.loaded);
    x.onload = () => {
      if (x.status >= 200 && x.status < 300) return resolve(x.responseText);
      let detail = `Upload failed (${x.status}).`;
      try {
        detail = JSON.parse(x.responseText).detail ?? detail;
      } catch {
        // not JSON: e.g. a reverse proxy's error page
        if (x.status === 413) detail = 'The reverse proxy in front of the panel refused the upload as too large.';
      }
      reject(new ApiError(x.status, detail));
    };
    x.onerror = () => reject(new ApiError(0, 'The upload was interrupted. Is the panel reachable?'));
    x.onabort = () => reject(new ApiError(0, 'Upload cancelled.'));
    if (signal.aborted) return reject(new ApiError(0, 'Upload cancelled.'));
    signal.addEventListener('abort', () => x.abort(), { once: true });
    x.send(body);
  });
}
