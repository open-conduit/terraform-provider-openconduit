resource "aws_sns_topic_subscription" "alarms" {
  topic_arn              = aws_sns_topic.alarms.arn
  protocol               = "https"
  endpoint               = openconduit_scope.alarms.aws_sns_url
  endpoint_auto_confirms = true
}
