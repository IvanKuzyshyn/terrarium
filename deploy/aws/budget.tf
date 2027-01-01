# Only sends emails: AWS goes on and keeps charging. For the whole account, because a filter by tag works only
# after someone has activated the tag in the billing console, and would miss costs without one.
resource "aws_budgets_budget" "monthly" {
  name         = "terrarium"
  budget_type  = "COST"
  time_unit    = "MONTHLY"
  limit_amount = "50"
  limit_unit   = "USD"

  dynamic "notification" {
    for_each = [
      { type = "ACTUAL", percent = 80 },
      { type = "ACTUAL", percent = 100 },
      # Comes first, but not in the first five weeks, when AWS has too little data for a forecast.
      { type = "FORECASTED", percent = 100 },
    ]
    content {
      notification_type          = notification.value.type
      comparison_operator        = "GREATER_THAN"
      threshold                  = notification.value.percent
      threshold_type             = "PERCENTAGE"
      subscriber_email_addresses = [var.alert_email]
    }
  }
}
