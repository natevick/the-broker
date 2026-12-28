#!/usr/bin/env bash
set -euo pipefail
[ "$(id -u)" = 0 ] || { echo "provision.sh runs as root" >&2; exit 1; }
user=${1:?usage: provision.sh <test-user>}
export DEBIAN_FRONTEND=noninteractive
apt-get update -qq
apt-get install -y -qq --no-install-recommends \
  ca-certificates curl git jq perl procps psmisc python3 python3-yaml sudo unzip util-linux \
  openssl postgresql postgresql-client zsh vim-tiny dbus-user-session rsync cron software-properties-common >/dev/null
apt-get install -y -qq --no-install-recommends docker-cli >/dev/null 2>&1 \
  || apt-get install -y -qq --no-install-recommends docker.io >/dev/null
go_version=1.27.5
if ! GOTOOLCHAIN=local /usr/local/go/bin/go version 2>/dev/null | grep -q "go$go_version "; then
  rm -rf /usr/local/go
  curl -fsSL "https://go.dev/dl/go$go_version.linux-$(dpkg --print-architecture).tar.gz" | tar -xz -C /usr/local
fi
aws_version=2.34.26
if ! aws --version 2>/dev/null | grep -q "aws-cli/$aws_version "; then
  tmp=$(mktemp -d)
  curl -fsSL "https://awscli.amazonaws.com/awscli-exe-linux-$(uname -m)-$aws_version.zip" -o "$tmp/aws.zip"
  unzip -q "$tmp/aws.zip" -d "$tmp"
  "$tmp/aws/install" --update >/dev/null
  rm -rf "$tmp"
fi
for u in agent operator agentrun; do
  id -u "$u" >/dev/null 2>&1 || { getent group "$u" >/dev/null && useradd -m -g "$u" "$u" || useradd -m "$u"; }
done
loginctl enable-linger "$user"
