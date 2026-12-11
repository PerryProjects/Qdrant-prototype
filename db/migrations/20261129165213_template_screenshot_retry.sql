-- Drop index "email_templates_unindexed_idx" from table: "email_templates"
DROP INDEX "email_templates_unindexed_idx";
-- Create index "email_templates_unindexed_idx" to table: "email_templates"
CREATE INDEX "email_templates_unindexed_idx" ON "email_templates" ("id") WHERE ((status <> 'indexed'::text) OR ((screenshot_key = ''::text) AND (source_screenshot <> ''::text)));
