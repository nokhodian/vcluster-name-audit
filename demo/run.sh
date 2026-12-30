#!/bin/sh
# Runs the tool on the sample data in this folder. Needs no cluster.
set -eu
cd "$(dirname "$0")/.."
mkdir -p bin
go build -o bin/vcluster-name-audit .
names=bin/demo-names.json
rm -f "$names"

show() {
	echo
	echo "\$ vcluster-name-audit $*"
	status=0
	bin/vcluster-name-audit "$@" || status=$?
	echo "[exit status $status]"
}

echo "INPUT IS SAMPLE DATA written for this demo. No live cluster is used."
show audit --vcluster suffix demo/virtual.yaml
show plan --vcluster suffix --host demo/host.json --names "$names" --write demo/virtual.yaml
echo
echo "--- the same command again ---"
show plan --vcluster suffix --host demo/host.json --names "$names" --write demo/virtual.yaml
