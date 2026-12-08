import { ApiError } from '../api/client';

// The admin API's error codes (A§1.3), and the guard's refusal, as the
// sentences the reason dialog shows. iam-api's own message is shown only
// for invalid_request, whose wording is iam-api's (never user input).
const sentences: Record<string, string> = {
  reason_required: 'The reason must be 10 to 500 characters.',
  self_change: "You can't change your own access. Ask another administrator to make this change.",
  last_admin: 'Nothing changed: iam-admins and super-admins must each keep at least one active member.',
  not_found: 'Nothing changed: that user, group, role, entry or link no longer exists. Reload the page.',
  conflict: 'Nothing changed: a group or role with that code already exists.',
  session_store_unavailable: "Nothing changed: sessions couldn't be updated. Try again in a moment.",
  unavailable: 'Nothing changed: the IAM service is unavailable. Try again in a moment.',
  upstream_unavailable: 'Nothing changed: the IAM service could not be reached. Try again in a moment.',
  forbidden: "You don't have access to make this change.",
};

export function errorSentence(err: unknown): string {
  if (err instanceof ApiError) {
    if (err.code === 'invalid_request') return `Nothing changed: ${err.message}.`;
    return sentences[err.code] ?? err.message;
  }
  return err instanceof Error ? err.message : String(err);
}
