locals {
  region = "us-west-2"

  context_tags = data.context_tags.backend
  name         = data.context_label.backend.rendered

  app_secrets = sensitive(
    jsondecode(data.aws_secretsmanager_secret_version.mfl_secrets.secret_string)
  )

  username            = var.username != null ? var.username : local.app_secrets["username"]
  password            = var.password != null ? var.password : local.app_secrets["password"]
  api_key             = var.api_key != null ? var.api_key : local.app_secrets["api_key"]
  fantasypros_api_key = var.fantasypros_api_key != null ? var.fantasypros_api_key : local.app_secrets["fantasypros_api_key"]
  league_id           = var.league_id != null ? var.league_id : local.app_secrets["league_id"]
  franchise_id        = var.franchise_id != null ? var.franchise_id : local.app_secrets["franchise_id"]
  league_year         = var.league_year != null ? var.league_year : local.app_secrets["league_year"]


  tags = local.context_tags.tags
}

data "aws_secretsmanager_secret_version" "mfl_secrets" {
  secret_id = "mfl-secrets20250905223506929400000001"
}
