-- +goose Up
ALTER TABLE enroll_tokens
    ALTER COLUMN created_by DROP NOT NULL,
    ADD COLUMN single_use boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT enroll_tokens_actor CHECK (created_by IS NOT NULL OR single_use),
    ADD CONSTRAINT enroll_tokens_single_use_expiry CHECK (NOT single_use OR expires_at IS NOT NULL);

-- +goose Down
DELETE FROM enroll_tokens WHERE created_by IS NULL;
ALTER TABLE enroll_tokens
    DROP CONSTRAINT enroll_tokens_actor,
    DROP CONSTRAINT enroll_tokens_single_use_expiry,
    DROP COLUMN single_use,
    ALTER COLUMN created_by SET NOT NULL;
