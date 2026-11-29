-- Drop index "images_created_idx" from table: "images"
DROP INDEX "images_created_idx";
-- Create index "images_owner_created_idx" to table: "images"
CREATE INDEX "images_owner_created_idx" ON "images" ("owner_id", "created_at" DESC, "id" DESC);
-- Images without an owner (registered by the importer before it assigned one) go to the first administrator, as the
-- importer does now; otherwise no user could find them.
UPDATE "images" SET "owner_id" = (SELECT "id" FROM "users" WHERE "role" = 'admin' ORDER BY "created_at", "id" LIMIT 1)
WHERE "owner_id" IS NULL;
