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

resource "terraform_data" "gone" {
  input = "bye"
}

resource "terraform_data" "forgotten" {
  input = "keep"
}

resource "terraform_data" "old" {
  input = "same"
}

output "size" {
  value = terraform_data.plain.output
}
