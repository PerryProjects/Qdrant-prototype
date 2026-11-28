variable "dev_url" {
  type = string
  # A throw-away database Atlas uses to compute diffs. The default needs Docker; point it at any empty
  # Postgres database instead with: DEV_URL='postgres://user:pw@host/atlas_dev?sslmode=disable&search_path=public' task db:diff -- name
  default = "docker://postgres/19/dev?search_path=public"
}

env "local" {
  src = "file://db/schema.sql"
  dev = var.dev_url
  migration {
    dir = "file://db/migrations"
  }
}
