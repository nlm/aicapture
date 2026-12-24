#!/bin/sh
# Runs the tests that load eBPF programs on other kernels, in virtual machines:
#   scripts/test-kernels.sh 5.10 6.6
# Needs QEMU, access to /dev/kvm and https://github.com/go-vimto/vimto. The
# kernels are the ones that Cilium publishes for this purpose.
set -eu
cd "$(dirname "$0")/.."
dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT
packages="bundledtls flowspy privdrop"
for package in $packages; do
	CGO_ENABLED=0 go test -c -o "$dir/$package" "./internal/$package"
done
cat >"$dir/run" <<'EOF'
# Traffic to loopback addresses isn't recorded, so the tests need another one.
ip addr add 192.0.2.2/24 dev lo && ip link set lo up && exec "$@"
EOF
failed=
for kernel; do
	for package in $packages; do
		echo "Linux $kernel: $package"
		(cd "internal/$package" && AICAPTURE_BPF_INTEGRATION=1 vimto -kernel "ghcr.io/cilium/ci-kernels:$kernel" \
			-memory 1G -smp cpus=2 -sudo exec -- /bin/sh "$dir/run" "$dir/$package" -test.v) >"$dir/log" 2>&1 || failed="$failed $kernel/$package"
		grep -E '^(--- (FAIL|SKIP)|    .*_test\.go|PASS|FAIL|Error)' "$dir/log" || cat "$dir/log"
	done
done
[ -z "$failed" ] || { echo "Failed:$failed"; exit 1; }
