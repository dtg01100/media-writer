#!/usr/bin/env bats
bats_require_minimum_version 1.5.0
# sbverify-fetch-retry.bats — the verifier source fetch must survive a flaky
# connection.
#
# The scheduled windows CI on main died (#436) because one `git fetch` from
# git.kernel.org hit a dropped connection and the script exited immediately:
#
#   fatal: unable to access 'https://git.kernel.org/...': Failed to connect
#   Error: building at STEP "RUN /src/build-sbverify.sh /out/sbverify":
#          while running runtime: exit status 128
#
# The next run of the same commit passed, so this is a transient-network
# class failure, not a code bug. build-sbverify.sh now retries each fetch
# three times (the shape deploy.sh already uses for skopeo). These tests pin
# that retry behavior with a stubbed git: a fetch that recovers must not
# fail the build, and a fetch that never recovers must still give up after
# exactly three attempts with a FATAL message.

setup() {
    REPO_ROOT="$(cd "$BATS_TEST_DIRNAME/../.." && pwd)"
    SCRIPT="$REPO_ROOT/packaging/build-sbverify.sh"
    STUBDIR="$BATS_TEST_TMPDIR/stubs"
    mkdir -p "$STUBDIR"
    export GIT_LOG="$BATS_TEST_TMPDIR/git.log"
    export SLEEP_LOG="$BATS_TEST_TMPDIR/sleep.log"
    export ATTEMPTS="$BATS_TEST_TMPDIR/attempts"
    export STATE="$BATS_TEST_TMPDIR/state"
    echo 0 > "$ATTEMPTS"
    : > "$GIT_LOG"
    : > "$SLEEP_LOG"

    # The revs the script must verify against; parsed from the script so the
    # test does not pin copies of them.
    SOURCE_REV=$(sed -n 's/^SOURCE_REV=//p' "$SCRIPT")
    CCAN_REV=$(sed -n 's/^CCAN_REV=//p' "$SCRIPT")
    export SOURCE_REV CCAN_REV

    cat > "$STUBDIR/git" <<'STUB'
#!/bin/bash
echo "git $*" >> "$GIT_LOG"
case "$*" in
    *fetch*)
        n=$(cat "$ATTEMPTS"); n=$((n + 1)); echo "$n" > "$ATTEMPTS"
        # FAIL_N: fail every fetch up to and including this attempt number.
        if [ "$n" -le "${FAIL_N:-0}" ]; then
            echo "fatal: unable to access stub remote" >&2
            exit 128
        fi
        # Record which rev the last successful fetch was for, so the
        # rev-parse check downstream sees the value the script expects.
        for arg in "$@"; do
            case "$arg" in
                "$SOURCE_REV") echo sbsigntools > "$STATE" ;;
                "$CCAN_REV") echo ccan > "$STATE" ;;
            esac
        done
        exit 0 ;;
    *"rev-parse HEAD"*)
        [ "$(cat "$STATE" 2>/dev/null)" = ccan ] && echo "$CCAN_REV" || echo "$SOURCE_REV"
        exit 0 ;;
    *"ls-tree HEAD lib/ccan.git"*)
        echo "100644 blob $CCAN_REV	0	lib/ccan.git"
        exit 0 ;;
    *) exit 0 ;;
esac
STUB
    cat > "$STUBDIR/sleep" <<'STUB'
#!/bin/bash
echo "sleep $*" >> "$SLEEP_LOG"
STUB
    chmod +x "$STUBDIR/git" "$STUBDIR/sleep"
    export PATH="$STUBDIR:$PATH"
    OUTDIR="$BATS_TEST_TMPDIR/out"
}

run_script() {
    run bash "$SCRIPT" "$OUTDIR"
}

@test "build-sbverify.sh is syntactically valid" {
    run bash -n "$SCRIPT"
    [ "$status" -eq 0 ]
}

@test "a transient fetch failure is retried and the build proceeds past it" {
    # Fail the first two fetch attempts; the third must succeed.
    export FAIL_N=2
    # -127: the stubbed environment has no autogen.sh, so after the fetch
    # stage the script is expected to die with "command not found".
    run -127 bash "$SCRIPT" "$OUTDIR"
    # The stubbed environment has no autogen.sh, so the script still fails
    # later — but never with the fetch FATAL, and only after retrying.
    [ "$status" -ne 0 ]
    [[ "$output" != *"FATAL: could not fetch"* ]]
    # 2 failures + 1 success for sbsigntools, then 1 success for ccan.
    [ "$(cat "$ATTEMPTS")" -eq 4 ]
    grep -q "attempt 1/3" <<< "$output"
    grep -q "attempt 2/3" <<< "$output"
    # Backoff slept between the failed attempts.
    [ "$(wc -l < "$SLEEP_LOG")" -eq 2 ]
}

@test "a fetch that never recovers gives up after exactly three attempts" {
    export FAIL_N=99
    run_script
    [ "$status" -ne 0 ]
    [[ "$output" == *"FATAL: could not fetch"* ]]
    [ "$(cat "$ATTEMPTS")" -eq 3 ]
    grep -q "attempt 1/3" <<< "$output"
    grep -q "attempt 2/3" <<< "$output"
    [[ "$output" != *"attempt 3/3"* ]]
}