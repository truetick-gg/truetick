// Auth error strings the form reacts to, shared by the server action that
// returns them (app/actions.ts) and the form that renders them — a copy in each
// would drift, and the form's follow-up links would silently stop appearing.
export const EMAIL_TAKEN = "That email is already registered";
export const INVALID_EMAIL = "That doesn't look like a valid email address.";
export const PASSWORD_TOO_SHORT = "Password must be at least 8 characters";
