"""The four-step flow (choose → destination → progress → done/error) as a
pure state machine. The window renders whatever state this holds; the
controller feeds it helper events. No GTK here, so it is unit-testable.
"""

from __future__ import annotations

import enum
import math
import os
import re
import time
from dataclasses import dataclass
from typing import Callable

from . import launch, protocol, strings
from .catalog import Catalog, Target
from .protocol import Drive

# A manifest digest pins the exact image bytes a cell link means.
_DIGEST = re.compile(r"sha256:[0-9a-fA-F]{64}")


class Step(enum.Enum):
    LOADING = "loading"
    CHOOSE = "choose"
    DESTINATION = "destination"
    PROGRESS = "progress"
    DONE = "done"
    ERROR = "error"


class Stage(enum.Enum):
    PREPARING = "preparing"
    DOWNLOADING = "downloading"
    BUILDING = "building"
    WAITING_PERMISSION = "waiting-permission"
    WRITING = "writing"
    VERIFYING = "verifying"
    CANCELLING = "cancelling"


class Part(enum.Enum):
    """The stages the progress page lists, in order."""

    DOWNLOAD = "download"
    BUILD = "build"
    WRITE = "write"
    CHECK = "check"


_STAGE_PARTS = {
    Stage.PREPARING: Part.DOWNLOAD,
    Stage.DOWNLOADING: Part.DOWNLOAD,
    Stage.BUILDING: Part.BUILD,
    Stage.WAITING_PERMISSION: Part.WRITE,
    Stage.WRITING: Part.WRITE,
    Stage.VERIFYING: Part.CHECK,
}

# The build phases in the order the helper emits them (helper/PROTOCOL.md).
BUILD_PHASE_ORDER = ("unpack", "overlay", "erofs", "esp", "iso")
# A download rate needs a few seconds of data before it means anything.
_ETA_MIN_SECONDS = 3.0


class Notice(enum.Enum):
    CANCELLED = "cancelled"
    LINK_INVALID = "link-invalid"
    LINK_UNKNOWN_TARGET = "link-unknown-target"
    LINK_BUSY = "link-busy"


class InvalidTransition(RuntimeError):
    pass


@dataclass(frozen=True)
class Source:
    """What to fetch or build: a catalog target, a build-request.json file,
    or (with cell set) a prepared installer image."""

    label: str
    save_name: str
    target_id: str = ""
    request_path: str = ""
    cell: str = ""
    digest: str = ""

    @property
    def key(self) -> str:
        base = self.target_id or f"request:{self.request_path}"
        if self.cell:
            base += f"|cell:{self.cell}"
        return base

    @property
    def cell_text(self) -> str:
        """The prepared image as the pages show it: where it comes from,
        and its digest when the link or the request pins one."""
        return f"{self.cell} ({self.digest})" if self.digest else self.cell

    def build_args(self) -> list[str]:
        if self.cell:
            return ["--cell", self.cell]
        if self.target_id:
            return ["--target", self.target_id]
        return ["--request", self.request_path]

    @classmethod
    def from_target(cls, catalog: Catalog, target: Target) -> "Source":
        desktop = catalog.desktop(target.desktop)
        base = catalog.base(target.base)
        label = strings.SOURCE_LABEL.format(
            desktop=desktop.label if desktop else target.desktop,
            base=base.label if base else target.base,
        )
        return cls(label=label, save_name=f"tunaos-{target.base}-{target.desktop}.iso", target_id=target.id)

    @classmethod
    def from_request(cls, path: str, data: object) -> "Source":
        """A build-request.json exported from projectbluefin.io (BuildRequest v1).
        Raises ValueError when data does not look like one."""
        if not isinstance(data, dict) or not isinstance(data.get("image"), str) or not data["image"]:
            raise ValueError("not a build request")
        image = data["image"]
        if data.get("schemaVersion") != 1:
            raise ValueError("unsupported build request version")
        options = data.get("options") if isinstance(data.get("options"), dict) else {}
        label = options.get("label") if isinstance(options.get("label"), str) else ""
        name = options.get("outputFilename") if isinstance(options.get("outputFilename"), str) else ""
        name = os.path.basename(name)
        if not name:
            name = os.path.splitext(os.path.basename(path))[0] + ".iso"
        cell = data.get("cell") if isinstance(data.get("cell"), str) else ""
        digest = data.get("digest") if isinstance(data.get("digest"), str) else ""
        if cell:
            launch.cell_ref(cell)
            if not launch.cell_in_namespace(cell, image):
                raise ValueError("cell is outside the request image's registry and organization")
        if digest and not _DIGEST.fullmatch(digest):
            raise ValueError("bad cell digest")
        return cls(label=label or os.path.basename(path), save_name=name, request_path=path,
                   cell=cell, digest=digest)


@dataclass(frozen=True)
class DriveDestination:
    drive: Drive
    label: str


@dataclass(frozen=True)
class FileDestination:
    path: str


Destination = DriveDestination | FileDestination


def stage_for_phase(phase: str) -> Stage:
    if phase in protocol.DOWNLOAD_PHASES:
        return Stage.DOWNLOADING
    if phase in protocol.WRITE_PHASES:
        return Stage.WRITING
    if phase in protocol.VERIFY_PHASES:
        return Stage.VERIFYING
    return Stage.BUILDING


def error_text(error: protocol.Error | None) -> tuple[str, str]:
    """(title, body) of the error page: plain words, the amounts of a
    storage error, and the next step of an image mismatch."""
    if error is None:
        return strings.ERROR_TITLE_FALLBACK, ""
    title = strings.ERROR_TITLE.get(error.kind, strings.ERROR_TITLE_FALLBACK)
    if error.kind == "storage" and error.required_bytes > 0:
        amounts = strings.ERROR_STORAGE_AMOUNTS.format(
            required=math.ceil(error.required_bytes / 1e9), available=int(error.available_bytes // 1e9))
        return title, f"{amounts} {strings.ERROR_STORAGE_NEXT}"
    if error.kind == "image-mismatch":
        return title, " ".join(p for p in (error.message, strings.ERROR_IMAGE_MISMATCH_NEXT) if p)
    return title, error.message


class Flow:
    def __init__(self, clock: Callable[[], float] = time.monotonic) -> None:
        self.step = Step.LOADING
        self.catalog: Catalog | None = None
        self.source: Source | None = None
        self.destination: Destination | None = None
        self.stage = Stage.PREPARING
        self.part = Part.DOWNLOAD  # the listed stage that is running (kept while cancelling)
        self.progress: protocol.Progress | None = None
        self.error: protocol.Error | None = None
        self.result: protocol.Done | None = None
        self._notice: Notice | None = None
        self.pending_target: tuple[str, str, str] | None = None  # a link that arrived before the catalog
        self._listeners: list[Callable[["Flow"], None]] = []
        self._clock = clock
        self._download_mark: tuple[float, int] | None = None  # (time, bytes) of the first download event
        self._progress_at = 0.0

    # -- observation -------------------------------------------------
    def connect(self, listener: Callable[["Flow"], None]) -> None:
        self._listeners.append(listener)

    def _changed(self) -> None:
        for listener in list(self._listeners):
            listener(self)

    def take_notice(self) -> Notice | None:
        notice, self._notice = self._notice, None
        return notice

    @property
    def fraction(self) -> float | None:
        """Progress of the current stage, None = unknown (pulse). A phase at
        100 % with no next event yet is still working (packing, syncing):
        pulse rather than sit at 100 %."""
        if self.progress is None or stage_for_phase(self.progress.phase) != self.stage:
            return None
        fraction = self.progress.fraction
        return None if fraction is None or fraction >= 1.0 else fraction

    @property
    def parts(self) -> list[Part]:
        """The stages this job goes through: a prepared image (cell) is not
        built, and saving a file neither writes nor checks a stick."""
        parts = [Part.DOWNLOAD]
        if self.source is None or not self.source.cell:
            parts.append(Part.BUILD)
        if self.writes_drive:
            parts += [Part.WRITE, Part.CHECK]
        return parts

    @property
    def build_step(self) -> tuple[int, int, str] | None:
        """(number, count, phase) of the running build phase, 1-based."""
        if self.stage is not Stage.BUILDING or self.progress is None:
            return None
        phase = self.progress.phase
        if phase not in BUILD_PHASE_ORDER:
            return None
        return BUILD_PHASE_ORDER.index(phase) + 1, len(BUILD_PHASE_ORDER), phase

    @property
    def seconds_left(self) -> float | None:
        """Rough time left of the download, from its rate so far."""
        progress, mark = self.progress, self._download_mark
        if self.stage is not Stage.DOWNLOADING or progress is None or progress.total <= 0 or mark is None:
            return None
        elapsed, done = self._progress_at - mark[0], progress.current - mark[1]
        if elapsed < _ETA_MIN_SECONDS or done <= 0:
            return None
        return max(0, progress.total - progress.current) * elapsed / done

    @property
    def writes_drive(self) -> bool:
        return isinstance(self.destination, DriveDestination)

    def _set_stage(self, stage: Stage) -> None:
        self.stage = stage
        part = _STAGE_PARTS.get(stage)
        if part is Part.BUILD and self.source is not None and self.source.cell:
            part = Part.DOWNLOAD  # fetching a prepared image has no build
        if part is not None:
            self.part = part

    def _require(self, *steps: Step) -> None:
        if self.step not in steps:
            raise InvalidTransition(f"{self.step.value} does not accept this")

    # -- transitions -------------------------------------------------
    def catalog_loaded(self, catalog: Catalog) -> None:
        self._require(Step.LOADING)
        self.catalog = catalog
        self.step = Step.CHOOSE
        self._changed()
        if self.pending_target is not None:
            pending, self.pending_target = self.pending_target, None
            self.open_target(*pending)

    def open_target(self, target_id: str, cell: str = "", digest: str = "") -> None:
        """A link (`--target ID` or bluefin-media-writer://build?target=ID):
        select that catalog target exactly like picking it on step 1 and
        pressing Continue, then wait on step 2 for the user to choose where
        it goes. Never starts a job. Unknown target: notice, nothing selected.
        A cell names the prepared image to fetch instead of building; a
        digest pins its manifest. A cell outside the target's catalog registry
        and organization is refused the same way."""
        if self.step is Step.PROGRESS:
            self._notify(Notice.LINK_BUSY)
            return
        if self.catalog is None:
            self.pending_target = (target_id, cell, digest)  # applied by catalog_loaded
            return
        target = self.catalog.target(target_id)
        if target is None:
            self._notify(Notice.LINK_UNKNOWN_TARGET)
            return
        if cell and not launch.cell_in_namespace(cell, target.image):
            self._notify(Notice.LINK_INVALID)
            return
        self.source = Source.from_target(self.catalog, target)
        if cell:
            self.source = Source(label=self.source.label, save_name=self.source.save_name,
                                 target_id=self.source.target_id, cell=cell, digest=digest)
        self.destination = None
        self.error = None
        self.result = None
        self.step = Step.DESTINATION
        self._changed()

    def link_rejected(self) -> None:
        """A link or --target value that is not one (see launch.py)."""
        self._notify(Notice.LINK_INVALID)

    def link_busy(self) -> None:
        """A link arrived while another job (moving this computer) runs."""
        self._notify(Notice.LINK_BUSY)

    def _notify(self, notice: Notice) -> None:
        self._notice = notice
        self._changed()

    def choose(self, source: Source) -> None:
        self._require(Step.CHOOSE)
        self.source = source
        self.step = Step.DESTINATION
        self._changed()

    def back(self) -> None:
        self._require(Step.DESTINATION)
        self.step = Step.CHOOSE
        self._changed()

    def start(self, destination: Destination) -> None:
        self._require(Step.DESTINATION)
        self.destination = destination
        self.step = Step.PROGRESS
        self._set_stage(Stage.PREPARING)
        self._download_mark = None
        self.progress = None
        self.error = None
        self.result = None
        self._changed()

    def on_progress(self, event: protocol.Progress) -> None:
        self._require(Step.PROGRESS)
        if self.stage is Stage.CANCELLING:
            return
        self.progress = event
        self._set_stage(stage_for_phase(event.phase))
        self._progress_at = self._clock()
        if self.stage is Stage.DOWNLOADING and (self._download_mark is None or event.current < self._download_mark[1]):
            self._download_mark = (self._progress_at, event.current)
        self._changed()

    def build_done(self, done: protocol.Done) -> None:
        """The ISO exists. File destination: finished. Drive: ask to write."""
        self._require(Step.PROGRESS)
        if self.stage is Stage.CANCELLING:
            return
        self.progress = None
        if isinstance(self.destination, FileDestination):
            self.result = done
            self.step = Step.DONE
        else:
            self._set_stage(Stage.WAITING_PERMISSION)
        self._changed()

    def write_started(self) -> None:
        self._require(Step.PROGRESS)
        if self.stage is Stage.CANCELLING:
            return
        self._set_stage(Stage.WRITING)
        self.progress = None
        self._changed()

    def write_done(self, done: protocol.Done) -> None:
        self._require(Step.PROGRESS)
        self.result = done
        self.step = Step.DONE
        self._changed()

    def cancel(self) -> None:
        self._require(Step.PROGRESS)
        self.stage = Stage.CANCELLING
        self._changed()

    def cancelled(self) -> None:
        """The running job stopped after a cancel request (or was refused)."""
        self._require(Step.PROGRESS)
        self.step = Step.DESTINATION
        self.destination = None
        self.progress = None
        self._notice = Notice.CANCELLED
        self._changed()

    def fail(self, kind: str, message: str) -> None:
        self.fail_with(protocol.Error(kind=kind, message=message))

    def fail_with(self, error: protocol.Error) -> None:
        """A helper `error` event, kept whole (a storage error names amounts)."""
        if error.kind == "cancelled" and self.step is Step.PROGRESS:
            self.cancelled()
            return
        self.error = error
        self.step = Step.ERROR
        self._changed()

    def retry(self) -> None:
        self._require(Step.ERROR)
        self.error = None
        if self.catalog is None:
            self.step = Step.LOADING
        elif self.source is None:
            self.step = Step.CHOOSE
        else:
            self.step = Step.DESTINATION
        self.destination = None
        self._changed()

    def choose_another(self) -> None:
        """From an error back to step 1, to pick a different system."""
        self._require(Step.ERROR)
        self.error = None
        self.destination = None
        self.step = Step.CHOOSE if self.catalog is not None else Step.LOADING
        self._changed()

    def start_over(self) -> None:
        self._require(Step.DONE)
        self.source = None
        self.destination = None
        self.result = None
        self.step = Step.CHOOSE
        self._changed()
