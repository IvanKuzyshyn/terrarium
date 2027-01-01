# Not the default VPC: its addresses, 172.31.0.0/16, include those of the sandbox network.
resource "aws_vpc" "terrarium" {
  cidr_block = "10.0.0.0/24"
}

resource "aws_internet_gateway" "terrarium" {
  vpc_id = aws_vpc.terrarium.id
}

# The instance has a public address because a NAT gateway costs more than half of the budget. Nothing can
# connect to that address: see the security group.
resource "aws_subnet" "terrarium" {
  vpc_id     = aws_vpc.terrarium.id
  cidr_block = aws_vpc.terrarium.cidr_block
  # Do not set associate_public_ip_address on the instance instead: a stopped instance has no public
  # address, and Terraform would replace it to get one.
  map_public_ip_on_launch = true
}

resource "aws_route_table" "terrarium" {
  vpc_id = aws_vpc.terrarium.id
  route {
    cidr_block = "0.0.0.0/0"
    gateway_id = aws_internet_gateway.terrarium.id
  }
}

resource "aws_route_table_association" "terrarium" {
  subnet_id      = aws_subnet.terrarium.id
  route_table_id = aws_route_table.terrarium.id
}

resource "aws_security_group" "terrarium" {
  name_prefix = "terrarium-"
  description = "No inbound connections"
  vpc_id      = aws_vpc.terrarium.id

  # Written out, so that Terraform also removes rules that someone adds by hand.
  ingress = []

  egress {
    description = "Model APIs, GitHub, registries and AWS"
    protocol    = "tcp"
    from_port   = 443
    to_port     = 443
    cidr_blocks = ["0.0.0.0/0"]
  }

  egress {
    description = "Ubuntu and Debian packages, which are signed"
    protocol    = "tcp"
    from_port   = 80
    to_port     = 80
    cidr_blocks = ["0.0.0.0/0"]
  }
}
