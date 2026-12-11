-- Create "boards" table
CREATE TABLE "boards" (
  "id" uuid NOT NULL,
  "owner_id" uuid NOT NULL,
  "name" text NOT NULL,
  "favorites" boolean NOT NULL DEFAULT false,
  "shared" boolean NOT NULL DEFAULT false,
  "created_at" timestamptz NOT NULL DEFAULT now(),
  "updated_at" timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY ("id"),
  CONSTRAINT "boards_owner_id_fkey" FOREIGN KEY ("owner_id") REFERENCES "users" ("id") ON UPDATE NO ACTION ON DELETE CASCADE
);
-- Create index "boards_favorites_idx" to table: "boards"
CREATE UNIQUE INDEX "boards_favorites_idx" ON "boards" ("owner_id") WHERE favorites;
-- Create index "boards_owner_idx" to table: "boards"
CREATE INDEX "boards_owner_idx" ON "boards" ("owner_id", "created_at");
-- Create "board_items" table
CREATE TABLE "board_items" (
  "board_id" uuid NOT NULL,
  "kind" text NOT NULL,
  "item_id" uuid NOT NULL,
  "added_at" timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY ("board_id", "kind", "item_id"),
  CONSTRAINT "board_items_board_id_fkey" FOREIGN KEY ("board_id") REFERENCES "boards" ("id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "board_items_kind_check" CHECK (kind = ANY (ARRAY['template'::text, 'image'::text]))
);
