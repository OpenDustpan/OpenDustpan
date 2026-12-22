variable "password" {
  type      = string
  sensitive = true
}

variable "size" {
  type = string
}

resource "terraform_data" "plain" {
  input = var.size
}

resource "terraform_data" "secret" {
  input = {
    user     = "app"
    password = var.password
    list     = [var.size, var.password]
  }
}

resource "terraform_data" "replaced" {
  input            = "x"
  triggers_replace = var.size
}

resource "terraform_data" "created_first" {
  triggers_replace = var.size
  lifecycle {
    create_before_destroy = true
  }
}

removed {
  from = terraform_data.forgotten
  lifecycle {
    destroy = false
  }
}

moved {
  from = terraform_data.old
  to   = terraform_data.new
}

resource "terraform_data" "new" {
  input = "same"
}

import {
  to = terraform_data.imported
  id = "abc"
}

resource "terraform_data" "imported" {
  input = "i"
}

resource "terraform_data" "created" {
  input = "fresh"
}

resource "terraform_data" "dependent" {
  input = terraform_data.created.id
}

data "terraform_remote_state" "later" {
  backend = "local"
  config = {
    path = terraform_data.created.id
  }
}

output "size" {
  value = terraform_data.plain.output
}
