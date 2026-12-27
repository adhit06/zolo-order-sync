#!/bin/sh
# tofu test can only look at resources it is told about. These checks keep new
# ones from appearing outside the places the tests read.
set -eu
cd "$(dirname "$0")"

fail() {
	echo "guardrail: $1" >&2
	exit 1
}

count() {
	cat ./*.tf modules/*/*.tf | grep -cE "$1" || true
}

[ "$(count '^resource "aws_vpc_security_group_ingress_rule"')" = 1 ] ||
	fail "add ingress to local.ingress in network.tf, not as a new resource"
[ "$(count 'aws_security_group_rule"|^[[:space:]]*ingress[[:space:]]*\{')" = 0 ] ||
	fail "ingress must go through local.ingress in network.tf"
[ "$(count '^resource "aws_iam_role_policy"')" = 2 ] ||
	fail "permissions belong in the two policies of modules/service"
[ "$(count 'policy_attachment"|managed_policy_arns|inline_policy')" = 0 ] ||
	fail "no attached or managed policies: the tests cannot see what they grant"
