/**
 * A rule's summary or description as people read it. The rules API returns annotations as the
 * rule defines them, Go templates included ("{{ $value | humanizePercentage }} of requests fail
 * in {{ $labels.service_namespace }}"); only a firing alert has them filled in. Each template
 * becomes a placeholder naming what goes there: ‹value›, ‹service_namespace›.
 */
export function readableRuleText(text: string): string {
  return text
    .replace(/\{\{-?\s*([^}]*?)\s*-?\}\}/g, (_m, expr: string) => {
      const label = /\$labels\.([A-Za-z_][A-Za-z0-9_]*)/.exec(expr) ?? /index \$labels "([^"]+)"/.exec(expr);
      if (label) {
        return `‹${label[1]}›`;
      }
      if (/^\$value\b/.test(expr)) {
        return '‹value›';
      }
      return '…';
    })
    .replace(/\s{2,}/g, ' ')
    .trim();
}
