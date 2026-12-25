variable "control_region" {
  description = "Region of the control plane, the database, Prometheus and half of the fleet."
  type        = string
  default     = "us-east-1"
}

variable "second_region" {
  description = "Region of the other half of the fleet."
  type        = string
  default     = "eu-west-1"
}

variable "servers_per_region" {
  description = "Fleet servers in each region. Every third one runs the old proxy version."
  type        = number
  default     = 3
  validation {
    condition     = var.servers_per_region >= 1 && var.servers_per_region <= 10
    error_message = "Between 1 and 10, because each one is billed."
  }
}

variable "image_tag" {
  description = "Tag of the control plane image in ECR. The first apply creates the repository, so tasks start once CI has pushed this tag."
  type        = string
  default     = "main"
}

variable "time_scale" {
  description = "Multiplies bake times. 1 is production, 0.1 makes a demo bearable."
  type        = number
  default     = 0.1
}

variable "alarm_email" {
  description = "Gets a message when the monthly budget is in danger."
  type        = string
}

variable "monthly_budget_usd" {
  type    = number
  default = 25
}

variable "github_repository" {
  description = "owner/name of the repository that may deploy. Empty: no deploy role."
  type        = string
  default     = ""
}
