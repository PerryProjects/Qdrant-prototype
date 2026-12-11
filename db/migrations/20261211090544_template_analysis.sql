-- Create "template_groups" table
CREATE TABLE "template_groups" (
  "id" integer NOT NULL,
  "label" text NOT NULL,
  "size" integer NOT NULL,
  PRIMARY KEY ("id")
);
-- Modify "email_templates" table
ALTER TABLE "email_templates" ADD COLUMN "group_id" integer NULL, ADD COLUMN "group_score" real NULL, ADD COLUMN "duplicate_group" uuid NULL, ADD COLUMN "duplicate_score" real NULL, ADD CONSTRAINT "email_templates_group_id_fkey" FOREIGN KEY ("group_id") REFERENCES "template_groups" ("id") ON UPDATE NO ACTION ON DELETE SET NULL;
-- Create index "email_templates_duplicate_idx" to table: "email_templates"
CREATE INDEX "email_templates_duplicate_idx" ON "email_templates" ("duplicate_group") WHERE (duplicate_group IS NOT NULL);
-- Create index "email_templates_group_idx" to table: "email_templates"
CREATE INDEX "email_templates_group_idx" ON "email_templates" ("group_id", "group_score" DESC) WHERE (group_id IS NOT NULL);
