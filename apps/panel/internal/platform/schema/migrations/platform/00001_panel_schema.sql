-- +goose Up
COMMENT ON SCHEMA panel IS 'Owned by the iceslab Go binary, migrated by goose. The schema public stays with Prisma.';

-- +goose Down
COMMENT ON SCHEMA panel IS NULL;
