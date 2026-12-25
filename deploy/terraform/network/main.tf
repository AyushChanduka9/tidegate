# A VPC with two public subnets and no NAT gateway, which would cost more than
# the servers behind it. Security groups let nothing in from the internet.
variable "region" { type = string }
variable "name" { type = string }
variable "cidr" { type = string }

data "aws_availability_zones" "here" {
  region = var.region
  state  = "available"
}

resource "aws_vpc" "this" {
  region               = var.region
  cidr_block           = var.cidr
  enable_dns_support   = true
  enable_dns_hostnames = true
  tags                 = { Name = var.name }
}

resource "aws_internet_gateway" "this" {
  region = var.region
  vpc_id = aws_vpc.this.id
}

resource "aws_subnet" "public" {
  count             = 2
  region            = var.region
  vpc_id            = aws_vpc.this.id
  cidr_block        = cidrsubnet(var.cidr, 8, count.index)
  availability_zone = data.aws_availability_zones.here.names[count.index]
  tags              = { Name = "${var.name}-${count.index}" }
}

resource "aws_route_table" "public" {
  region = var.region
  vpc_id = aws_vpc.this.id
}

resource "aws_route" "internet" {
  region                 = var.region
  route_table_id         = aws_route_table.public.id
  destination_cidr_block = "0.0.0.0/0"
  gateway_id             = aws_internet_gateway.this.id
}

resource "aws_route_table_association" "public" {
  count          = 2
  region         = var.region
  subnet_id      = aws_subnet.public[count.index].id
  route_table_id = aws_route_table.public.id
}

output "vpc_id" { value = aws_vpc.this.id }
output "cidr" { value = var.cidr }
output "subnet_ids" { value = aws_subnet.public[*].id }
output "route_table_id" { value = aws_route_table.public.id }
