#!/bin/sh
# tofu test can only look at resources it is told about. These checks keep new
# ones from appearing outside the places the tests read.
set -eu
cd "$(dirname "$0")"

fail() {
	echo "guardrail: $1" >&2
	exit 1
}

# OpenTofu loads these too, and the checks below would not see them.
[ -z "$(find . -name .terraform -prune -o \( -name '*.tofu' -o -name '*.tf.json' -o -name '*.tofu.json' \) -print)" ] ||
	fail "only .tf files: the checks do not read .tofu or JSON configuration"

count() {
	cat ./*.tf modules/*/*.tf | grep -cE "$1" || true
}

[ "$(count '^resource "aws_vpc_security_group_ingress_rule"')" = 1 ] ||
	fail "add ingress to local.ingress_rules in network.tf, not as a new resource"
[ "$(count 'aws_security_group_rule"')" = 0 ] ||
	fail "ingress must go through local.ingress_rules in network.tf"
# Inline ingress in any spelling: a block, a dynamic block or an argument. The
# one allowed is the worker's empty list.
[ "$(count '^[[:space:]]*(dynamic[[:space:]]+"ingress"|ingress[[:space:]]*[{=])')" = 1 ] &&
	[ "$(count '^[[:space:]]*ingress[[:space:]]*=[[:space:]]*\[\]')" = 1 ] ||
	fail "no inline ingress except the worker's empty list"
[ "$(count '^resource "aws_iam_role_policy"')" = 2 ] ||
	fail "permissions belong in the two policies of modules/service"
[ "$(count 'policy_attachment"|managed_policy_arns|inline_policy')" = 0 ] ||
	fail "no attached or managed policies: the tests cannot see what they grant"

# A test cannot read the target file, so it repeats the list: keep them equal.
[ "$(grep -v '^#' ops-first.targets)" = "$(sed -n '/target = \[/,/\]/p' tests/guardrails.tftest.hcl | sed '1d;$d;s/[ ,]//g')" ] ||
	fail "ops-first.targets and its test list different targets"
