-- OIDC login (M15, #165). oidc_subject is "<issuer>|<sub>" of the linked identity; oidc_email
-- lets an admin prepare an account that is linked at its first OIDC login.
ALTER TABLE users ADD COLUMN oidc_subject TEXT NOT NULL DEFAULT '';
ALTER TABLE users ADD COLUMN oidc_email TEXT NOT NULL DEFAULT '';
CREATE UNIQUE INDEX users_oidc_subject ON users (oidc_subject) WHERE oidc_subject != '';
