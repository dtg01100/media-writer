#!/usr/bin/env bats
# The migration suite's advisory mode (tests/e2e/lib/migration.sh,
# migration_record). Only the "Replace Windows" proof cell sets it; every
# other cell counts a failed migration check as a failure.

setup() {
    ARTIFACT_DIR="$BATS_TEST_TMPDIR"
    LEDGER="$BATS_TEST_TMPDIR/ledger"
    : > "$LEDGER"
    product_pass() { printf 'pass\t%s\n' "$1" >> "$LEDGER"; }
    product_fail() { printf 'fail\t%s\n' "$1" >> "$LEDGER"; }
    warn() { printf 'warn\t%s\n' "$1" >> "$LEDGER"; }
    info() { :; }
    infra_fail() { printf 'infra\t%s\n' "$1" >> "$LEDGER"; }
    # shellcheck source=/dev/null
    source "$BATS_TEST_DIRNAME/../e2e/lib/migration.sh"
    OUTPUT=$(printf 'RESULT\tPASS\tfolders\tok\nRESULT\tFAIL\tfonts\tmissing\nMIGRATION_CHECK_DONE\n')
}

@test "a failed migration check is a failure by default" {
    unset WOOTC_E2E_MIGRATION_ADVISORY
    migration_record phase2 "$OUTPUT" || true
    grep -q '^fail' "$LEDGER"
    ! grep -q '^warn' "$LEDGER"
    [ ! -e "$ARTIFACT_DIR/migration-advisory.tsv" ]
}

@test "advisory mode keeps the failure visible but out of the ledger" {
    WOOTC_E2E_MIGRATION_ADVISORY=1 migration_record phase2 "$OUTPUT" || true
    ! grep -q '^fail' "$LEDGER"
    grep -q '^warn' "$LEDGER"
    grep -q '^pass' "$LEDGER"
    [ "$(wc -l < "$ARTIFACT_DIR/migration-advisory.tsv")" -eq 1 ]
}

@test "only the replace-windows cell turns advisory mode on" {
    run grep -n 'WOOTC_E2E_MIGRATION_ADVISORY=1' "$BATS_TEST_DIRNAME/../e2e/run-e2e.sh"
    [ "$status" -eq 0 ]
    [ "${#lines[@]}" -eq 1 ]
    line=${lines[0]%%:*}
    block=$(sed -n '1,'"$line"'p' "$BATS_TEST_DIRNAME/../e2e/run-e2e.sh" | tac | grep -m1 -E '^if |^fi$')
    [ "$block" = 'if [ "$REPLACE_WINDOWS" = true ]; then' ]
}
