-- Create "rate_limits" table
CREATE TABLE "rate_limits" ("key" text NOT NULL, "window_start" timestamptz NOT NULL, "hits" integer NOT NULL, PRIMARY KEY ("key", "window_start"));
-- Create "users" table
CREATE TABLE "users" ("id" uuid NOT NULL, "email" text NOT NULL, "password_hash" text NOT NULL, "role" text NOT NULL, "created_at" timestamptz NOT NULL DEFAULT now(), "disabled_at" timestamptz NULL, PRIMARY KEY ("id"), CONSTRAINT "users_role_check" CHECK (role = ANY (ARRAY['admin'::text, 'user'::text])));
-- Create index "users_email_key" to table: "users"
CREATE UNIQUE INDEX "users_email_key" ON "users" ("email");
-- Create "images" table
CREATE TABLE "images" ("id" uuid NOT NULL, "owner_id" uuid NULL, "s3_key" text NOT NULL, "filename" text NOT NULL DEFAULT '', "content_type" text NOT NULL DEFAULT '', "size_bytes" bigint NOT NULL DEFAULT 0, "status" text NOT NULL DEFAULT 'pending', "model" text NOT NULL DEFAULT '', "error" text NOT NULL DEFAULT '', "created_at" timestamptz NOT NULL DEFAULT now(), "indexed_at" timestamptz NULL, PRIMARY KEY ("id"), CONSTRAINT "images_owner_id_fkey" FOREIGN KEY ("owner_id") REFERENCES "users" ("id") ON UPDATE NO ACTION ON DELETE SET NULL, CONSTRAINT "images_status_check" CHECK (status = ANY (ARRAY['pending'::text, 'indexed'::text, 'failed'::text])));
-- Create index "images_created_idx" to table: "images"
CREATE INDEX "images_created_idx" ON "images" ("created_at" DESC, "id" DESC);
-- Create index "images_s3_key_key" to table: "images"
CREATE UNIQUE INDEX "images_s3_key_key" ON "images" ("s3_key");
-- Create "refresh_tokens" table
CREATE TABLE "refresh_tokens" ("id" uuid NOT NULL, "user_id" uuid NOT NULL, "token_hash" text NOT NULL, "created_at" timestamptz NOT NULL DEFAULT now(), "expires_at" timestamptz NOT NULL, "revoked_at" timestamptz NULL, "replaced_by" uuid NULL, PRIMARY KEY ("id"), CONSTRAINT "refresh_tokens_user_id_fkey" FOREIGN KEY ("user_id") REFERENCES "users" ("id") ON UPDATE NO ACTION ON DELETE CASCADE);
-- Create index "refresh_tokens_expires_idx" to table: "refresh_tokens"
CREATE INDEX "refresh_tokens_expires_idx" ON "refresh_tokens" ("expires_at");
-- Create index "refresh_tokens_token_hash_key" to table: "refresh_tokens"
CREATE UNIQUE INDEX "refresh_tokens_token_hash_key" ON "refresh_tokens" ("token_hash");
-- Create index "refresh_tokens_user_idx" to table: "refresh_tokens"
CREATE INDEX "refresh_tokens_user_idx" ON "refresh_tokens" ("user_id");
