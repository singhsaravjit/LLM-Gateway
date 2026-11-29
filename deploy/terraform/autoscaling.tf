# Target-tracking autoscaling for the gateway service (issue #22).
#
# Default metric: ALB requests per gateway task. The gateway is I/O-bound: it
# spends most of each request waiting on the provider (~0.8 s), so CPU stays
# low even when a node is busy. Requests per task track the load directly.
# scaling_metric = "cpu" is there for comparison (Experiment 7), e.g. when the
# mock is set to answer in a few ms and the gateway itself becomes the work.
#
# Timing to expect (AWS-managed alarms on 1-minute metrics): scale-out after
# ~3 minutes above target, scale-in after ~15 minutes below it.
#
# Note: `terraform apply` resets the task count to gateway_desired_count;
# the autoscaler then moves it within [autoscaling_min, autoscaling_max].

resource "aws_appautoscaling_target" "gateway" {
  count              = var.enable_autoscaling ? 1 : 0
  service_namespace  = "ecs"
  resource_id        = "service/${aws_ecs_cluster.main.name}/${aws_ecs_service.gateway.name}"
  scalable_dimension = "ecs:service:DesiredCount"
  min_capacity       = var.autoscaling_min
  max_capacity       = var.autoscaling_max
}

resource "aws_appautoscaling_policy" "gateway" {
  count              = var.enable_autoscaling ? 1 : 0
  name               = "${local.name}-gateway-${var.scaling_metric}"
  policy_type        = "TargetTrackingScaling"
  service_namespace  = aws_appautoscaling_target.gateway[0].service_namespace
  resource_id        = aws_appautoscaling_target.gateway[0].resource_id
  scalable_dimension = aws_appautoscaling_target.gateway[0].scalable_dimension

  target_tracking_scaling_policy_configuration {
    predefined_metric_specification {
      predefined_metric_type = var.scaling_metric == "requests" ? "ALBRequestCountPerTarget" : "ECSServiceAverageCPUUtilization"
      resource_label         = var.scaling_metric == "requests" ? "${aws_lb.main.arn_suffix}/${aws_lb_target_group.gateway.arn_suffix}" : null
    }
    target_value       = var.scaling_metric == "requests" ? var.requests_per_target : var.cpu_target
    scale_out_cooldown = var.scale_out_cooldown
    scale_in_cooldown  = var.scale_in_cooldown
  }
}
