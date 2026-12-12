"""Verify-job retry invariants for .github/workflows/linux.yml (standard library
only so it runs inside the GNOME Platform runtime without PyYAML)."""

import os
import shlex
import subprocess

from conftest import HERE

LINUX_DIR = os.path.dirname(HERE)
REPO = os.path.dirname(LINUX_DIR)
WORKFLOW_PATH = os.path.join(REPO, ".github", "workflows", "linux.yml")


def parse_job_run_steps(workflow_text: str, job_name: str) -> dict[str, str]:
    """Extract `{step_name: run_script}` for `run: |` steps in one workflow job."""
    lines = workflow_text.splitlines()
    in_jobs = False
    in_job = False
    job_indent: int | None = None
    in_steps = False
    steps_indent: int | None = None
    current_name: str | None = None
    step_item_indent: int | None = None
    steps: dict[str, str] = {}

    i = 0
    while i < len(lines):
        raw = lines[i]
        stripped = raw.strip()
        indent = len(raw) - len(raw.lstrip(" "))

        if not stripped or stripped.startswith("#"):
            i += 1
            continue

        if not in_jobs:
            if indent == 0 and stripped == "jobs:":
                in_jobs = True
            i += 1
            continue

        if indent == 0:
            break

        if not in_job:
            if stripped == f"{job_name}:":
                in_job = True
                job_indent = indent
            i += 1
            continue

        assert job_indent is not None
        if indent <= job_indent:
            break

        if not in_steps:
            if stripped == "steps:":
                in_steps = True
                steps_indent = indent
            i += 1
            continue

        assert steps_indent is not None
        if indent <= steps_indent:
            break

        if stripped.startswith("- "):
            step_item_indent = indent
            current_name = None
            rest = stripped[2:].strip()
            if rest.startswith("name:"):
                current_name = rest.partition(":")[2].strip().strip("'\"")
            i += 1
            continue

        if step_item_indent is not None and indent == step_item_indent + 2:
            if stripped.startswith("name:"):
                current_name = stripped.partition(":")[2].strip().strip("'\"")
                i += 1
                continue
            if stripped == "run: |":
                block_lines: list[str] = []
                block_indent: int | None = None
                i += 1
                while i < len(lines):
                    braw = lines[i]
                    if not braw.strip():
                        block_lines.append("")
                        i += 1
                        continue
                    bindent = len(braw) - len(braw.lstrip(" "))
                    if bindent <= indent:
                        break
                    if block_indent is None:
                        block_indent = bindent
                    block_lines.append(braw[block_indent:])
                    i += 1
                if current_name is not None:
                    steps[current_name] = "\n".join(block_lines).rstrip("\n") + "\n"
                continue

        i += 1

    return steps


def load_verify_steps() -> dict[str, str]:
    with open(WORKFLOW_PATH, encoding="utf-8") as fh:
        return parse_job_run_steps(fh.read(), "verify")


def write_stub(bin_dir, name: str, body: str) -> None:
    path = bin_dir / name
    path.write_text("#!/bin/sh\nset -eu\n" + body, encoding="utf-8")
    os.chmod(path, 0o755)


def test_parse_job_run_steps_extracts_selected_job():
    sample = """
name: sample
jobs:
  first:
    steps:
      - name: Other step
        run: |
          echo other
  target:
    steps:
      - uses: actions/checkout@v7
      - name: First step
        run: |
          echo one

          echo two
      - name: Second step
        run: |
          echo three
"""
    steps = parse_job_run_steps(sample, "target")
    assert steps == {
        "First step": "echo one\n\necho two\n",
        "Second step": "echo three\n",
    }


def test_verify_steps_have_valid_bash_syntax():
    steps = load_verify_steps()
    assert steps, "expected run steps in verify job"
    for name, script in steps.items():
        res = subprocess.run(
            ["bash", "-n"],
            input=script,
            text=True,
            capture_output=True,
            check=False,
        )
        assert res.returncode == 0, f"bash -n failed for {name}: {res.stderr}"


def test_pip_install_keeps_error_output_visible():
    steps = load_verify_steps()
    unit_step = next(s for name, s in steps.items() if "Unit tests" in name)
    # Collapse line continuations so the pip invocation can be tokenized cleanly.
    joined = unit_step.replace("\\\n", " ")
    pip_lines = [line for line in joined.splitlines() if "pip install" in line]
    assert pip_lines, "expected pip install in verify unit-test step"
    for line in pip_lines:
        tokens = shlex.split(line)
        assert "-q" not in tokens and "--quiet" not in tokens


def test_pip_install_retries_transient_failure_and_cleans_target(tmp_path):
    steps = load_verify_steps()
    unit_step = next(s for name, s in steps.items() if "Unit tests" in name)

    bin_dir = tmp_path / "bin"
    bin_dir.mkdir()
    runner_temp = tmp_path / "runner_temp"
    runner_temp.mkdir()
    log_dir = tmp_path / "logs"
    log_dir.mkdir()

    write_stub(
        bin_dir,
        "python3",
        f"""
count_file="{log_dir}/pip_calls"
count=0
[ -f "$count_file" ] && count=$(cat "$count_file")
count=$((count + 1))
printf '%s\\n' "$count" > "$count_file"
target="{runner_temp}/pytest"
if [ "$count" -lt 3 ]; then
  mkdir -p "$target"
  touch "$target/stale.tmp"
  exit 1
fi
if [ -e "$target/stale.tmp" ]; then
  echo "stale file survived retry" >&2
  exit 2
fi
mkdir -p "$target"
touch "$target/ok.tmp"
""",
    )
    write_stub(
        bin_dir,
        "sleep",
        f"""
printf '%s\\n' "$1" >> "{log_dir}/sleeps"
""",
    )
    write_stub(
        bin_dir,
        "dbus-run-session",
        f"""
printf '%s\\n' "$*" >> "{log_dir}/dbus_calls"
""",
    )

    script_path = tmp_path / "unit_step.sh"
    script_path.write_text(unit_step, encoding="utf-8")

    env = os.environ.copy()
    env["PATH"] = f"{bin_dir}:{env.get('PATH', '')}"
    env["RUNNER_TEMP"] = str(runner_temp)
    env["GITHUB_WORKSPACE"] = str(tmp_path)
    env["APP"] = "io.projectbluefin.MediaWriter"

    res = subprocess.run(
        ["bash", "-e", str(script_path)],
        env=env,
        text=True,
        capture_output=True,
        check=False,
    )
    assert res.returncode == 0, res.stderr
    assert (log_dir / "pip_calls").read_text(encoding="utf-8").strip() == "3"
    assert (log_dir / "sleeps").read_text(encoding="utf-8").splitlines() == ["15", "30"]
    assert not (runner_temp / "pytest" / "stale.tmp").exists()
    assert (runner_temp / "pytest" / "ok.tmp").exists()
    assert len((log_dir / "dbus_calls").read_text(encoding="utf-8").splitlines()) == 1


def test_pip_install_stops_after_three_failures(tmp_path):
    steps = load_verify_steps()
    unit_step = next(s for name, s in steps.items() if "Unit tests" in name)

    bin_dir = tmp_path / "bin"
    bin_dir.mkdir()
    runner_temp = tmp_path / "runner_temp"
    runner_temp.mkdir()
    log_dir = tmp_path / "logs"
    log_dir.mkdir()

    write_stub(
        bin_dir,
        "python3",
        f"""
count_file="{log_dir}/pip_calls"
count=0
[ -f "$count_file" ] && count=$(cat "$count_file")
count=$((count + 1))
printf '%s\\n' "$count" > "$count_file"
exit 1
""",
    )
    write_stub(
        bin_dir,
        "sleep",
        f"""
printf '%s\\n' "$1" >> "{log_dir}/sleeps"
""",
    )
    write_stub(
        bin_dir,
        "dbus-run-session",
        f"""
printf '%s\\n' "$*" >> "{log_dir}/dbus_calls"
""",
    )

    script_path = tmp_path / "unit_step.sh"
    script_path.write_text(unit_step, encoding="utf-8")

    env = os.environ.copy()
    env["PATH"] = f"{bin_dir}:{env.get('PATH', '')}"
    env["RUNNER_TEMP"] = str(runner_temp)
    env["GITHUB_WORKSPACE"] = str(tmp_path)
    env["APP"] = "io.projectbluefin.MediaWriter"

    res = subprocess.run(
        ["bash", "-e", str(script_path)],
        env=env,
        text=True,
        capture_output=True,
        check=False,
    )
    assert res.returncode != 0
    assert (log_dir / "pip_calls").read_text(encoding="utf-8").strip() == "3"
    assert (log_dir / "sleeps").read_text(encoding="utf-8").splitlines() == ["15", "30"]
    assert not (log_dir / "dbus_calls").exists()


def test_install_bundle_retries_apt_and_flatpak(tmp_path):
    steps = load_verify_steps()
    install_step = next(s for name, s in steps.items() if "Install the bundle" in name)

    bin_dir = tmp_path / "bin"
    bin_dir.mkdir()
    log_dir = tmp_path / "logs"
    log_dir.mkdir()

    write_stub(
        bin_dir,
        "sudo",
        f"""
printf '%s\\n' "$*" >> "{log_dir}/sudo_calls"
case "$*" in
  *"update"*)
    case "$*" in
      *"APT::Update::Error-Mode=any"*) ;;
      *) echo "missing APT::Update::Error-Mode=any" >&2; exit 2 ;;
    esac
    ;;
  *"install"*)
    count_file="{log_dir}/apt_install_calls"
    count=0
    [ -f "$count_file" ] && count=$(cat "$count_file")
    count=$((count + 1))
    printf '%s\\n' "$count" > "$count_file"
    [ "$count" -ge 2 ]
    ;;
esac
""",
    )
    write_stub(
        bin_dir,
        "flatpak",
        f"""
printf '%s\\n' "$*" >> "{log_dir}/flatpak_calls"
case "$1" in
  install)
    count_file="{log_dir}/flatpak_install_calls"
    count=0
    [ -f "$count_file" ] && count=$(cat "$count_file")
    count=$((count + 1))
    printf '%s\\n' "$count" > "$count_file"
    [ "$count" -ge 2 ]
    ;;
esac
""",
    )
    write_stub(
        bin_dir,
        "sleep",
        f"""
printf '%s\\n' "$1" >> "{log_dir}/sleeps"
""",
    )

    script_path = tmp_path / "install_step.sh"
    script_path.write_text(install_step, encoding="utf-8")

    env = os.environ.copy()
    env["PATH"] = f"{bin_dir}:{env.get('PATH', '')}"
    env["BUNDLE"] = "Bluefin-Media-Writer-Linux-x86_64.flatpak"
    env["APP"] = "io.projectbluefin.MediaWriter"

    res = subprocess.run(
        ["bash", "-e", str(script_path)],
        env=env,
        text=True,
        capture_output=True,
        check=False,
    )
    assert res.returncode == 0, res.stderr
    assert (log_dir / "apt_install_calls").read_text(encoding="utf-8").strip() == "2"
    assert (log_dir / "flatpak_install_calls").read_text(encoding="utf-8").strip() == "2"
    assert (log_dir / "sleeps").read_text(encoding="utf-8").splitlines() == ["15", "15"]
    flatpak_calls = (log_dir / "flatpak_calls").read_text(encoding="utf-8").splitlines()
    assert any(call.startswith("info ") for call in flatpak_calls)


def test_install_bundle_fails_after_three_flatpak_errors(tmp_path):
    steps = load_verify_steps()
    install_step = next(s for name, s in steps.items() if "Install the bundle" in name)

    bin_dir = tmp_path / "bin"
    bin_dir.mkdir()
    log_dir = tmp_path / "logs"
    log_dir.mkdir()

    write_stub(bin_dir, "sudo", "exit 0\n")
    write_stub(
        bin_dir,
        "flatpak",
        f"""
printf '%s\\n' "$*" >> "{log_dir}/flatpak_calls"
if [ "$1" = "install" ]; then
  count_file="{log_dir}/flatpak_install_calls"
  count=0
  [ -f "$count_file" ] && count=$(cat "$count_file")
  count=$((count + 1))
  printf '%s\\n' "$count" > "$count_file"
  exit 1
fi
""",
    )
    write_stub(
        bin_dir,
        "sleep",
        f"""
printf '%s\\n' "$1" >> "{log_dir}/sleeps"
""",
    )

    script_path = tmp_path / "install_step.sh"
    script_path.write_text(install_step, encoding="utf-8")

    env = os.environ.copy()
    env["PATH"] = f"{bin_dir}:{env.get('PATH', '')}"
    env["BUNDLE"] = "Bluefin-Media-Writer-Linux-x86_64.flatpak"
    env["APP"] = "io.projectbluefin.MediaWriter"

    res = subprocess.run(
        ["bash", "-e", str(script_path)],
        env=env,
        text=True,
        capture_output=True,
        check=False,
    )
    assert res.returncode != 0
    assert (log_dir / "flatpak_install_calls").read_text(encoding="utf-8").strip() == "3"
    assert (log_dir / "sleeps").read_text(encoding="utf-8").splitlines() == ["15", "30"]
    flatpak_calls = (log_dir / "flatpak_calls").read_text(encoding="utf-8").splitlines()
    assert not any(call.startswith("info ") for call in flatpak_calls)
