import type { Decoder } from "./decode.js";

/** The HTTP methods that the description allows. */
export type OperationMethod = "GET" | "HEAD" | "POST" | "PUT" | "PATCH" | "DELETE";

/**
 * The security of an operation. "public" is an operation that needs no
 * sign-in: the transport sends no credential. "caller" is the default
 * security of the description.
 */
export type OperationSecurity = "public" | "caller";

/** Whether an operation takes a header. */
export type HeaderUse = "none" | "optional" | "required";

/** The media type of a request body. */
export type RequestMediaType = "application/json" | "application/merge-patch+json";

/** The static facts of one operation, as the description gives them. */
export interface OperationSpec {
  /** The operationId, for example "listViews". */
  readonly id: string;
  readonly method: OperationMethod;
  /** The path template, for example "/api/dustpan/v1/namespaces/{namespace}/views". */
  readonly path: string;
  /** The names of the path wildcards, in the order of the path. */
  readonly pathParameters: readonly string[];
  /** The names of the query parameters that the operation declares. */
  readonly queryParameters: readonly string[];
  /** The names of the query parameters that every call must give. */
  readonly requiredQueryParameters: readonly string[];
  readonly security: OperationSecurity;
  readonly idempotencyKey: Exclude<HeaderUse, "required">;
  readonly ifMatch: HeaderUse;
  /** True when the operation takes If-None-Match: *. */
  readonly createOnly: boolean;
  /** The media type of the request body, or undefined when the operation takes none. */
  readonly requestBody: RequestMediaType | undefined;
  /** True when the operation needs a body. */
  readonly requestBodyRequired: boolean;
  /**
   * The success statuses of the operation, in ascending order. An answer with
   * another status is invalid, also when it is a 2xx status.
   */
  readonly statuses: readonly number[];
}

/** A query value: one value, several values, or absent. */
export type QueryValue = string | readonly string[] | undefined;

/** One call of one operation, before the transport sends it. */
export interface OperationCall {
  readonly spec: OperationSpec;
  /** A value for each name of spec.pathParameters, not yet encoded. */
  readonly path: Readonly<Record<string, string>>;
  /** Only names of spec.queryParameters. */
  readonly query: Readonly<Record<string, QueryValue>>;
  /** The request body. Present only when spec.requestBody is set. */
  readonly body: unknown;
  /** The value for If-Match, or undefined. */
  readonly ifMatch: string | undefined;
  /** True to send If-None-Match: *, so that the call never replaces an object. */
  readonly createOnly: boolean;
  /**
   * The value for Idempotency-Key, or undefined. A transport sends a new
   * random key when spec.idempotencyKey is not "none" and this is undefined.
   */
  readonly idempotencyKey: string | undefined;
  readonly signal: AbortSignal | undefined;
}

/** The raw answer of a 2xx response, before validation. */
export interface OperationAnswer {
  readonly status: number;
  /** The parsed JSON body, or undefined for an answer with no body. */
  readonly body: unknown;
  /** The ETag header, or undefined. */
  readonly etag: string | undefined;
}

/**
 * The transport. A user of the package supplies one, or uses the default one
 * (createFetchTransport).
 *
 * send builds the URL from the base URL of the transport and spec.path only,
 * applies the credential that spec.security asks for, and sends the request.
 * For an answer with a 2xx status it returns the parsed body. It throws an
 * ApiError of kind "server" for an answer with any other status and an
 * ApiError of kind "transport" when no answer comes. It does not check the
 * status against spec.statuses and does not validate the body: execute does.
 */
export interface ApiTransport {
  readonly send: (call: OperationCall) => Promise<OperationAnswer>;
}

/** One operation: its static facts and the decoder of its answer. */
export interface Operation<O> {
  readonly spec: OperationSpec;
  /** The decoder of the body of the answer, or undefined for an answer with no body. */
  readonly decode: Decoder<O> | undefined;
}
