-- Google login, one Google account per member.
--
-- The subject is Google's stable identifier for an account ("sub" in the
-- ID token). The email address is deliberately not stored: the sub is what
-- login looks up, and keeping the address would put personal data in the
-- database without a use.
--
-- The column is NOT NULL with an empty default, so unlinking a member is an
-- update to '' rather than a NULL. The unique index skips that value: many
-- members have no Google account, but a Google account can belong to only one.

ALTER TABLE users ADD COLUMN google_subject TEXT NOT NULL DEFAULT '';

CREATE UNIQUE INDEX users_google_subject_idx ON users(google_subject)
WHERE google_subject != '';
