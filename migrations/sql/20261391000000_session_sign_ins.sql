-- Ending one session has to end the tokens it was used to get.
--
-- sign_ins maps the sign-in ID (the first token's jti) of each token minted
-- from a session to that token's expiry, in Unix seconds. Expired entries are
-- dropped when the next one is added.
ALTER TABLE sessions ADD COLUMN sign_ins JSONB NOT NULL DEFAULT '{}'::jsonb;
