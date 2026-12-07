/**
 * A readable message for anything a request can fail with. Grafana's fetch rejects with a plain
 * object ({ status, statusText, data }), not an Error, so `String(e)` reads "[object Object]":
 * this takes the message from the response body (`data.message`, `data.error`, or the text
 * itself), then the error's own message or status text.
 */
export function errorText(error: unknown): string {
  if (error instanceof Error) {
    return error.message || error.name || 'unknown error';
  }
  if (typeof error !== 'object' || error === null) {
    return String(error);
  }

  const data = (error as { data?: unknown }).data;
  if (typeof data === 'string' && data.trim()) {
    return data.trim();
  }
  if (typeof data === 'object' && data !== null) {
    const detail = data as { message?: unknown; error?: unknown; status?: unknown };
    for (const v of [detail.message, detail.error, detail.status]) {
      if (typeof v === 'string' && v.trim()) {
        return v.trim();
      }
    }
  }

  const message = (error as { message?: unknown }).message;
  if (typeof message === 'string' && message.trim()) {
    return message.trim();
  }

  const statusText = (error as { statusText?: unknown }).statusText;
  if (typeof statusText === 'string' && statusText.trim()) {
    return statusText.trim();
  }
  const status = (error as { status?: unknown }).status;
  if (typeof status === 'number') {
    return `HTTP ${status}`;
  }
  return 'unknown error';
}
