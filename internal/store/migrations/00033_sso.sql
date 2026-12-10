-- +goose Up
-- Sign-in through an identity server (docs/decisions.md, "Single sign-on").
-- An identity is a stable (provider, issuer, subject) triple: for OIDC the
-- issuer URL and the "sub" claim, for LDAP the server URL and the entry's
-- id attribute (entryUUID, objectGUID) or its DN. username and email are the
-- last values the identity server sent, shown in the UI only; they never
-- decide who signs in. One identity per issuer and user.
CREATE TABLE user_identities (
    id            TEXT PRIMARY KEY,
    user_id       TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    provider      TEXT NOT NULL CHECK (provider IN ('oidc', 'ldap')),
    issuer        TEXT NOT NULL,
    subject       TEXT NOT NULL,
    username      TEXT NOT NULL DEFAULT '',
    email         TEXT NOT NULL DEFAULT '',
    created_at    INTEGER NOT NULL,
    last_login_at INTEGER,
    UNIQUE (provider, issuer, subject),
    UNIQUE (user_id, provider, issuer)
);
CREATE INDEX user_identities_user ON user_identities (user_id);

-- An admin's invitation: the first single sign-on whose verified email or
-- username equals value is linked to this user, then the row is removed.
CREATE TABLE user_sso_invites (
    user_id    TEXT PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
    value      TEXT NOT NULL UNIQUE COLLATE NOCASE,
    created_at INTEGER NOT NULL
);

-- how the session was signed in: password, passkey, oidc, ldap ('' = before
-- this column, or setup and dev sign-ins)
ALTER TABLE sessions ADD COLUMN method TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE sessions DROP COLUMN method;
DROP TABLE user_sso_invites;
DROP TABLE user_identities;
