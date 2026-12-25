module "control" {
  source = "./network"
  region = var.control_region
  name   = "tidegate-control"
  cidr   = "10.40.0.0/16"
}

module "second" {
  source = "./network"
  region = var.second_region
  name   = "tidegate-second"
  cidr   = "10.41.0.0/16"
}

# Agents and Prometheus talk across regions over private addresses.
resource "aws_vpc_peering_connection" "regions" {
  region      = var.control_region
  vpc_id      = module.control.vpc_id
  peer_vpc_id = module.second.vpc_id
  peer_region = var.second_region
}

resource "aws_vpc_peering_connection_accepter" "regions" {
  region                    = var.second_region
  vpc_peering_connection_id = aws_vpc_peering_connection.regions.id
  auto_accept               = true
}

resource "aws_route" "to_second" {
  region                    = var.control_region
  route_table_id            = module.control.route_table_id
  destination_cidr_block    = module.second.cidr
  vpc_peering_connection_id = aws_vpc_peering_connection_accepter.regions.id
}

resource "aws_route" "to_control" {
  region                    = var.second_region
  route_table_id            = module.second.route_table_id
  destination_cidr_block    = module.control.cidr
  vpc_peering_connection_id = aws_vpc_peering_connection_accepter.regions.id
}

# control.tidegate.internal is the name in the server certificate.
resource "aws_route53_zone" "internal" {
  name = "tidegate.internal"
  vpc {
    vpc_id     = module.control.vpc_id
    vpc_region = var.control_region
  }
  vpc {
    vpc_id     = module.second.vpc_id
    vpc_region = var.second_region
  }
}

resource "aws_route53_record" "control" {
  zone_id = aws_route53_zone.internal.zone_id
  name    = "control.tidegate.internal"
  type    = "A"
  alias {
    name                   = aws_lb.control.dns_name
    zone_id                = aws_lb.control.zone_id
    evaluate_target_health = false
  }
}
