/**
 * Names of failed requests' status codes, HTTP or gRPC, like the backend's (statuscodes.go):
 * the span-metric chart's series come named from there, the TraceQL chart's are named here.
 */

/** gRPC status codes' names, by code (google.rpc.Code). */
const GRPC_STATUS_NAMES = [
  'OK',
  'CANCELLED',
  'UNKNOWN',
  'INVALID_ARGUMENT',
  'DEADLINE_EXCEEDED',
  'NOT_FOUND',
  'ALREADY_EXISTS',
  'PERMISSION_DENIED',
  'RESOURCE_EXHAUSTED',
  'FAILED_PRECONDITION',
  'ABORTED',
  'OUT_OF_RANGE',
  'UNIMPLEMENTED',
  'INTERNAL',
  'UNAVAILABLE',
  'DATA_LOSS',
  'UNAUTHENTICATED',
];

/** What a status code belongs to: "http", "grpc", or "" for a request without one. */
export type StatusProtocol = 'http' | 'grpc' | '';

/** A gRPC status code with its name ("13 INTERNAL"), the bare code for one gRPC does not define. */
export function grpcCodeName(code: string): string {
  const name = /^\d+$/.test(code) ? GRPC_STATUS_NAMES[Number(code)] : undefined;
  return name ? `${code} ${name}` : code;
}

/**
 * A status in the "Errors by status code" chart: an HTTP code as is ("500"), a gRPC one with its
 * name ("13 INTERNAL"), "no status code (gRPC)" for a gRPC request without one and "no status
 * code" for a request without any.
 */
export function statusCodeName(code: string, protocol?: string): string {
  if (protocol === 'grpc') {
    return code ? grpcCodeName(code) : 'no status code (gRPC)';
  }
  return code || 'no status code';
}

/** A status in a table: "HTTP 500", "gRPC 13 INTERNAL", "gRPC, no status code" or "No status code". */
export function statusCodeLabel(code: string, protocol?: string): string {
  if (protocol === 'grpc') {
    return code ? `gRPC ${grpcCodeName(code)}` : 'gRPC, no status code';
  }
  return code ? `HTTP ${code}` : 'No status code';
}
