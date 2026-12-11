-- Create "email_templates" table
CREATE TABLE "email_templates" (
  "id" uuid NOT NULL,
  "slug" text NOT NULL DEFAULT '',
  "subject" text NOT NULL DEFAULT '',
  "preheader" text NOT NULL DEFAULT '',
  "company" text NOT NULL DEFAULT '',
  "body" text NOT NULL DEFAULT '',
  "first_cta" text NOT NULL DEFAULT '',
  "summary" text NOT NULL DEFAULT '',
  "primary_category" text NOT NULL DEFAULT '',
  "categories" jsonb NOT NULL DEFAULT '[]',
  "tags" jsonb NOT NULL DEFAULT '[]',
  "tonality" jsonb NOT NULL DEFAULT '[]',
  "target_audience" text NOT NULL DEFAULT '',
  "published_at" timestamptz NULL,
  "source_screenshot" text NOT NULL DEFAULT '',
  "screenshot_key" text NOT NULL DEFAULT '',
  "status" text NOT NULL DEFAULT 'pending',
  "text_model" text NOT NULL DEFAULT '',
  "image_model" text NOT NULL DEFAULT '',
  "error" text NOT NULL DEFAULT '',
  "imported_at" timestamptz NOT NULL DEFAULT now(),
  "indexed_at" timestamptz NULL,
  PRIMARY KEY ("id"),
  CONSTRAINT "email_templates_status_check" CHECK (status = ANY (ARRAY['pending'::text, 'indexed'::text, 'failed'::text]))
);
-- Create index "email_templates_unindexed_idx" to table: "email_templates"
CREATE INDEX "email_templates_unindexed_idx" ON "email_templates" ("id") WHERE (status <> 'indexed'::text);
