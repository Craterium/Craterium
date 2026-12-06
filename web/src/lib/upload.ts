// Chunked uploads (internal/httpapi/uploads.go). A reverse proxy limits how
// big one request may be (Cloudflare 100 MB, nginx 1 MB unless raised), so a
// file goes up in parts, several at once, and a part that fails is sent
// again. Parts start at 10 MiB; when the proxy refuses one as too large (413)
// the upload starts over with smaller parts, and later uploads keep that
// size. The upload endpoint then gets ?upload=<id>&async=1 instead of a body:
// the panel answers at once and does the work (moving the file into place,
// unpacking an archive) in the background, so a proxy's response timeout
// (Cloudflare: 100 s) cannot cut it off; the browser asks for the result.

import { ApiError, del, post } from './api.ts';

/** parts sent at the same time */
const PARALLEL = 4;
/** attempts per part before the upload fails */
const ATTEMPTS = 5;
/** part sizes to try, largest first; 960 KiB fits nginx's default 1 MB limit */
const SIZES = [10 << 20, 4 << 20, 960 << 10, 480 << 10];
/** the size that worked last; remembered in this browser, so a reload does not try again */
const SIZE_KEY = 'crt.upload.partSize';
let sizeIndex = (() => {
  try {
    const i = SIZES.indexOf(Number(localStorage.getItem(SIZE_KEY)));
    return i < 0 ? 0 : i;
  } catch {
    return 0;
  }
})();
/** how often the result of the last step is asked for */
const POLL_MS = 1000;

class TooLarge extends Error {}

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
  for (;;) {
    try {
      return await uploadWith<T>(SIZES[sizeIndex], url, file, onprogress, signal);
    } catch (e) {
      if (!(e instanceof TooLarge)) throw e;
      if (sizeIndex >= SIZES.length - 1) {
        throw new ApiError(413, `The reverse proxy in front of the panel refuses even ${SIZES[sizeIndex] >> 10} KB per request. Raise its limit (nginx: client_max_body_size 16m;).`);
      }
      sizeIndex++;
      try {
        localStorage.setItem(SIZE_KEY, String(SIZES[sizeIndex]));
      } catch {
        // private mode: retried next time
      }
      onprogress?.(0, file.size);
    }
  }
}

async function uploadWith<T>(chunkSize: number, url: string, file: Blob, onprogress?: Progress, signal?: AbortSignal): Promise<T> {
  if (signal?.aborted) throw new ApiError(0, 'Upload cancelled.');
  const s = await post<Started>('/uploads', { size: file.size, chunk_size: chunkSize });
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
    return await finish<T>(url + (url.includes('?') ? '&' : '?') + 'upload=' + encodeURIComponent(s.id) + '&async=1', s.id, inner.signal);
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
      if (status === 413) throw new TooLarge();
      if (signal.aborted || attempt >= ATTEMPTS || !retryable(status)) throw e;
      await new Promise((r) => setTimeout(r, 500 * 2 ** attempt));
    }
  }
}

async function finish<T>(url: string, id: string, signal: AbortSignal): Promise<T> {
  // the panel answers 202 at once and does the work in the background; a
  // panel from before that answers with the result itself
  let text = await xhrStatus('POST', url, signal);
  while (text.status === 202) {
    await new Promise((r) => setTimeout(r, POLL_MS));
    if (signal.aborted) throw new ApiError(0, 'Upload cancelled.');
    try {
      text = await xhrStatus('GET', `/api/v1/uploads/${encodeURIComponent(id)}`, signal);
    } catch (e) {
      // a dropped poll is asked again; the work goes on in the panel
      if (e instanceof ApiError && retryable(e.status) && !signal.aborted) continue;
      throw e;
    }
  }
  try {
    return (text.body ? JSON.parse(text.body) : undefined) as T;
  } catch {
    return undefined as T;
  }
}

async function xhrStatus(method: string, url: string, signal: AbortSignal) {
  let status = 0;
  const body = await xhr(method, url, null, undefined, signal, (s) => (status = s));
  return { status, body };
}

/** XMLHttpRequest, for upload progress (fetch has none); resolves with the body */
function xhr(method: string, url: string, body: Blob | null, onprogress: ((n: number) => void) | undefined, signal: AbortSignal, onstatus?: (s: number) => void) {
  return new Promise<string>((resolve, reject) => {
    const x = new XMLHttpRequest();
    x.open(method, url);
    x.setRequestHeader('Content-Type', 'application/octet-stream');
    x.setRequestHeader('Accept', 'application/json');
    if (onprogress) x.upload.onprogress = (e) => onprogress(e.loaded);
    x.onload = () => {
      onstatus?.(x.status);
      if (x.status >= 200 && x.status < 300) return resolve(x.responseText);
      let detail = `Upload failed (${x.status}).`;
      try {
        detail = JSON.parse(x.responseText).detail ?? detail;
      } catch {
        // not JSON: e.g. a reverse proxy's error page
        if (x.status === 413) detail = 'The reverse proxy in front of the panel refused the upload as too large.';
        else if (x.status === 524 || x.status === 504) detail = 'The reverse proxy gave up waiting for the panel.';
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
