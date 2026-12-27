variable "name" {
  description = "Prefix of the roles' names, e.g. ledger-dev."
  type        = string

  validation {
    condition     = can(regex("^[a-z][a-z0-9-]{1,22}[a-z0-9]$", var.name))
    error_message = "name: 3 to 24 lower-case letters, digits and hyphens, starting with a letter."
  }
}

variable "repository" {
  description = "The GitHub repository, owner/name."
  type        = string
  default     = "dydanz/fintech-ledger-playground"

  validation {
    condition     = can(regex("^[A-Za-z0-9-]+/[A-Za-z0-9._-]+$", var.repository))
    error_message = "repository is owner/name."
  }
}

variable "repository_id" {
  description = "The repository's numeric id (gh api repos/<owner>/<name> --jq .id)."
  type        = string

  validation {
    condition     = can(regex("^[0-9]+$", var.repository_id))
    error_message = "repository_id is a number."
  }
}

variable "repository_owner_id" {
  description = "The owner's numeric id (gh api users/<owner> --jq .id)."
  type        = string

  validation {
    condition     = can(regex("^[0-9]+$", var.repository_owner_id))
    error_message = "repository_owner_id is a number."
  }
}

variable "ref" {
  description = "The only git ref whose jobs get in."
  type        = string
  default     = "refs/heads/main"

  validation {
    condition     = can(regex("^refs/heads/[A-Za-z0-9._/-]+$", var.ref))
    error_message = "ref is one full branch ref, refs/heads/<branch>, without wildcards."
  }
}

variable "workflows" {
  description = "One entry per workflow that needs the cloud: its `name:` and the IAM policies it gets, label => ARN (an ARN of a policy made in the same run isn't known yet; its label is). `environment` is the GitHub environment its jobs run in: `cloud`, with the required reviewer, unless said otherwise. The key names its role."
  type = map(object({
    environment = optional(string, "cloud")
    name        = string
    policies    = map(string)
  }))

  validation {
    condition     = alltrue([for w in values(var.workflows) : can(regex("^[A-Za-z0-9_-]+$", w.environment))])
    error_message = "workflows: environment is a GitHub environment's name."
  }
  validation {
    condition     = length(var.workflows) > 0 && alltrue([for n, w in var.workflows : can(regex("^[a-z][a-z0-9-]{0,8}[a-z0-9]$", n)) && can(regex("^[A-Za-z0-9][A-Za-z0-9 _-]*$", w.name))])
    error_message = "workflows: keys of 2 to 10 lower-case letters, digits and hyphens; name is the workflow's name, without wildcards."
  }
  validation {
    condition     = length(distinct([for w in values(var.workflows) : "${w.name} ${w.environment}"])) == length(var.workflows)
    error_message = "workflows: each workflow once in an environment."
  }
  validation {
    condition     = alltrue([for a in flatten([for w in values(var.workflows) : values(w.policies)]) : !can(regex("/(AdministratorAccess|PowerUserAccess|IAMFullAccess)$", a))])
    error_message = "workflows: name the policies a workflow needs, never AdministratorAccess, PowerUserAccess or IAMFullAccess."
  }
}

variable "tags" {
  description = "Tags on everything, for the bill."
  type        = map(string)
  default     = {}
}
