output "tunnel" {
  description = "Opens the dashboard and the API on http://localhost:8080."
  value       = "aws ssm start-session --region ${var.control_region} --target ${aws_instance.prometheus.id} --document-name AWS-StartPortForwardingSessionToRemoteHost --parameters host=control.tidegate.internal,portNumber=8080,localPortNumber=8080"
}

output "servers" {
  description = "Names that need a certificate, see scripts/aws-secrets.sh."
  value       = keys(local.servers)
}

output "control_region" { value = var.control_region }
output "image_repository" { value = aws_ecr_repository.tidegated.repository_url }
output "artifact_bucket" { value = aws_s3_bucket.artifacts.bucket }
output "deploy_role" { value = one(aws_iam_role.deploy[*].arn) }
