import { SCOPE_PATTERN } from "./store";

/** Validates a request's `scopes`: a non-empty list of scope names. Returns the error otherwise. */
export function parseScopes(value: unknown): string[] | string {
  if (!Array.isArray(value) || value.length === 0) return "scopes: a non-empty list, e.g. [\"coding\"]";
  const bad = value.find((s) => typeof s !== "string" || !SCOPE_PATTERN.test(s));
  if (bad !== undefined) return `scopes: ${JSON.stringify(bad)} isn't a scope name (lowercase letters, digits, '-')`;
  return [...new Set(value as string[])].sort();
}
