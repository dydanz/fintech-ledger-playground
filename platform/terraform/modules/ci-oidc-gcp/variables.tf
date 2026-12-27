variable "project_id" {
  description = "The Google Cloud project: one per environment."
  type        = string
}

variable "name" {
  description = "Prefix of the pool and the service accounts, e.g. ledger-dev."
  type        = string

  validation {
    # A service account's id is at most 30 characters: <name>-ci-<workflow>.
    condition     = can(regex("^[a-z][a-z0-9-]{1,14}[a-z0-9]$", var.name))
    error_message = "name: 3 to 16 lower-case letters, digits and hyphens, starting with a letter."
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
  description = "One entry per workflow that needs the cloud: its file under .github/workflows and its project roles. `environment` is the GitHub environment its jobs run in: `cloud`, with the required reviewer, unless said otherwise. The key names its service account."
  type = map(object({
    environment = optional(string, "cloud")
    file        = string
    roles       = set(string)
  }))

  validation {
    condition     = alltrue([for w in values(var.workflows) : can(regex("^[A-Za-z0-9_-]+$", w.environment))])
    error_message = "workflows: environment is a GitHub environment's name."
  }
  validation {
    condition     = length(var.workflows) > 0 && alltrue([for n, w in var.workflows : can(regex("^[a-z][a-z0-9-]{0,8}[a-z0-9]$", n)) && can(regex("^[a-z0-9-]+\\.yml$", w.file))])
    error_message = "workflows: keys of 2 to 10 lower-case letters, digits and hyphens; file is a name such as drift.yml."
  }
  validation {
    condition     = alltrue([for w in values(var.workflows) : length(setintersection(w.roles, ["roles/owner", "roles/editor"])) == 0])
    error_message = "workflows: name the roles a workflow needs, never roles/owner or roles/editor."
  }
}
