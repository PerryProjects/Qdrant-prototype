-- Modify "images" table
ALTER TABLE "images" ADD COLUMN "queued_at" timestamptz NULL;
-- Create index "images_pending_idx" to table: "images"
CREATE INDEX "images_pending_idx" ON "images" ("created_at") WHERE (status = 'pending'::text);
