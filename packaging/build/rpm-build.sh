#!/usr/bin/env bash
# packaging/build/rpm-build.sh: builds and lints the .rpm (contracts
# §27.7). Runs inside the rpm tool image (the pinned Fedora image plus
# rpm-build, rpmlint and systemd-rpm-macros) with no network; /w/bwf.spec
# is the filled-in spec, /w/src/root the staged package tree.
# Environment: RARCH (x86_64 or aarch64), the pinned versions (asserted),
# SKIP_LINT, SOURCE_DATE_EPOCH. Writes /w/out/*.rpm and /w/rpmlint.txt.
set -euo pipefail

for p in "rpm-build:$RPMBUILD_VERSION" "rpmlint:$RPMLINT_VERSION" "systemd-rpm-macros:$RPM_MACROS_VERSION"; do
	v=$(rpm -q --qf '%{VERSION}-%{RELEASE}' "${p%%:*}")
	[ "$v" = "${p#*:}" ] || { echo "${p%%:*} is $v, pinned ${p#*:}: update the pin in scripts/release.sh and DECISIONS.md after a lint run" >&2; exit 1; }
done

rpmbuild -bb --target "$RARCH" \
	--define "_topdir /w/top" --define "_sourcedir /w/src" --define "_rpmdir /w/out" \
	--define "_build_name_fmt %%{NAME}-%%{VERSION}-%%{RELEASE}.%%{ARCH}.rpm" \
	/w/bwf.spec
if [ "$SKIP_LINT" != 1 ]; then
	# Zero errors and warnings; the accepted ones are filtered with a
	# comment in packaging/rpm/rpmlint.toml.
	rpmlint --strict --config /w/rpmlint.toml /w/out/*.rpm | tee /w/rpmlint.txt
fi
