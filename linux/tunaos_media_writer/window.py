"""The main window: a start page that picks a mode, then one
AdwNavigationView page per step of that mode, rendered from Flow (write a
USB installer) or MigrateFlow (move this computer to Bluefin)."""

from __future__ import annotations

import json

import gi

gi.require_version("Gtk", "4.0")
gi.require_version("Adw", "1")

from gi.repository import Adw, Gdk, Gio, GLib, Gtk  # noqa: E402

from . import APP_ID, strings
from .catalog import host_platform
from .controller import Controller, DriveChoice
from .flow import DriveDestination, FileDestination, Flow, Notice, Part, Source, Stage, Step, error_text
from .migrate import RUN_STAGE_COUNT, MigrateFlow, MigrateStep, Offer, Unavailable
from .migrate_controller import MigrateController
from .modes import Mode, Modes

_CSS = b"""
.desktop-card { padding: 12px 18px; min-height: 64px; }
flowboxchild { padding: 0; border-radius: 12px; }
flowboxchild:selected { background: none; }
flowboxchild:selected .desktop-card { box-shadow: inset 0 0 0 2px @accent_bg_color; }
.done-page image.icon { color: @success_color; }
.stage-mark { min-width: 16px; }
.tag { padding: 2px 8px; border-radius: 99px; background: alpha(@warning_bg_color, 0.2); color: @warning_color; }
"""

_PART_LABELS = {
    Part.DOWNLOAD: strings.PART_DOWNLOAD,
    Part.BUILD: strings.PART_BUILD,
    Part.WRITE: strings.PART_WRITE,
    Part.CHECK: strings.PART_CHECK,
}

_STAGE_LABELS = {
    Stage.PREPARING: strings.STAGE_PREPARING,
    Stage.DOWNLOADING: strings.STAGE_DOWNLOADING,
    Stage.BUILDING: strings.STAGE_BUILDING,
    Stage.WAITING_PERMISSION: strings.STAGE_WAITING_PERMISSION,
    Stage.WRITING: strings.STAGE_WRITING,
    Stage.VERIFYING: strings.STAGE_VERIFYING,
    Stage.CANCELLING: strings.STAGE_CANCELLING,
}

_STEP_PAGES = {
    Step.LOADING: ["choose"],
    Step.CHOOSE: ["choose"],
    Step.DESTINATION: ["choose", "destination"],
    Step.PROGRESS: ["progress"],
    Step.DONE: ["done"],
    Step.ERROR: ["error"],
}

_NOTICES = {
    Notice.CANCELLED: strings.CANCELLED,
    Notice.LINK_INVALID: strings.LINK_INVALID,
    Notice.LINK_UNKNOWN_TARGET: strings.LINK_UNKNOWN_TARGET,
    Notice.LINK_BUSY: strings.LINK_BUSY,
}


def install_css() -> None:
    provider = Gtk.CssProvider()
    provider.load_from_data(_CSS, -1)
    Gtk.StyleContext.add_provider_for_display(
        Gdk.Display.get_default(), provider, Gtk.STYLE_PROVIDER_PRIORITY_APPLICATION
    )


def _label(text: str = "", *classes: str, wrap: bool = True, xalign: float | None = None) -> Gtk.Label:
    label = Gtk.Label(label=text, wrap=wrap, justify=Gtk.Justification.CENTER)
    if xalign is not None:
        label.set_xalign(xalign)
        label.set_justify(Gtk.Justification.LEFT)
    for css in classes:
        label.add_css_class(css)
    return label


def _pill(text: str, *classes: str) -> Gtk.Button:
    button = Gtk.Button(label=text, halign=Gtk.Align.CENTER)
    button.add_css_class("pill")
    for css in classes:
        button.add_css_class(css)
    return button


def _page(tag: str, title: str, content: Gtk.Widget, can_pop: bool = True) -> tuple[Adw.NavigationPage, Adw.HeaderBar]:
    header = Adw.HeaderBar()
    view = Adw.ToolbarView(content=content)
    view.add_top_bar(header)
    page = Adw.NavigationPage(title=title, tag=tag, child=view, can_pop=can_pop)
    return page, header


def _scrolled(child: Gtk.Widget) -> Gtk.ScrolledWindow:
    clamp = Adw.Clamp(maximum_size=600, child=child)
    return Gtk.ScrolledWindow(child=clamp, hscrollbar_policy=Gtk.PolicyType.NEVER, vexpand=True)


def format_size(size: int) -> str:
    return GLib.format_size(size)


def _navigate(nav: Adw.NavigationView, pages: dict[str, Adw.NavigationPage], tags: list[str]) -> None:
    stack = nav.get_navigation_stack()
    current = [stack.get_item(i).get_tag() for i in range(stack.get_n_items())]
    if current == tags:
        return
    if current == tags[:-1]:
        nav.push(pages[tags[-1]])
    elif current[:-1] == tags:
        nav.pop()
    else:
        nav.replace([pages[t] for t in tags])


def _menu_button(*items: tuple[str, str]) -> Gtk.MenuButton:
    """The main menu: page-specific (label, action) items, then About."""
    menu = Gio.Menu()
    for label, action in items:
        menu.append(label, action)
    menu.append(strings.ABOUT, "app.about")
    return Gtk.MenuButton(icon_name="open-menu-symbolic", menu_model=menu, primary=True,
                          tooltip_text=strings.MAIN_MENU)


def _loading(title: str = "") -> Adw.StatusPage:
    """A loading state: an AdwSpinner in place of the status icon."""
    return Adw.StatusPage(title=title, paintable=Adw.SpinnerPaintable())


def _expander(title: str, child: Gtk.Widget) -> Gtk.Expander:
    return Gtk.Expander(label=title, child=child)


def _start_button(modes: Modes) -> Gtk.Button:
    button = Gtk.Button(icon_name="go-previous-symbolic", tooltip_text=strings.BACK_TO_START)
    button.connect("clicked", lambda *_: modes.set(Mode.START))
    return button


class MainWindow(Adw.ApplicationWindow):
    def __init__(self, app: Adw.Application, flow: Flow, controller: Controller, modes: Modes,
                 migrate_flow: MigrateFlow, migrate_controller: MigrateController) -> None:
        # 360 x 294: the smallest size the GNOME HIG asks an app to fit.
        super().__init__(application=app, title=strings.APP_NAME, default_width=640, default_height=720,
                         width_request=360, height_request=294)
        self.flow = flow
        self.controller = controller
        self.modes = modes
        self.platform = host_platform()
        self._rendered_step: Step | None = None
        self._rendered_source: Source | None = None
        self._desktop_ids: list[str] = []
        self._base_ids: list[str] = []
        self._drive_rows: list[Gtk.Widget] = []
        self._pulse_id = 0
        self.confirm_dialog: Adw.AlertDialog | None = None
        self.details_dialog: Adw.Dialog | None = None
        self.quit_dialog: Adw.AlertDialog | None = None

        self.toasts = Adw.ToastOverlay()
        self.nav = Adw.NavigationView()
        self.mode_stack = Gtk.Stack(transition_type=Gtk.StackTransitionType.CROSSFADE)
        self.toasts.set_child(self.mode_stack)
        self.set_content(self.toasts)

        self.pages = {
            "choose": self._build_choose(),
            "destination": self._build_destination(),
            "progress": self._build_progress(),
            "done": self._build_done(),
            "error": self._build_error(),
        }
        for page in self.pages.values():
            self.nav.add(page)
        self.nav.replace([self.pages["choose"]])
        self.nav.connect("popped", self._on_popped)
        self.migrate = MigratePages(self, migrate_flow, migrate_controller)
        self.mode_stack.add_named(self._build_start(), Mode.START.value)
        self.mode_stack.add_named(self.nav, Mode.WRITE.value)
        self.mode_stack.add_named(self.migrate.nav, Mode.MIGRATE.value)
        self._quit_confirmed = False
        self.connect("close-request", self._on_close_request)
        open_request = Gio.SimpleAction.new("open-request", None)
        open_request.connect("activate", lambda *_: self._open_request())
        self.add_action(open_request)

        flow.connect(self._render)
        controller.connect_drives(self._render_drives)
        modes.connect(self._render_mode)
        self._render_drives(controller.drives)
        self._render(flow)
        self._render_mode(modes.mode)

    # -- page construction -------------------------------------------
    def _build_start(self) -> Gtk.Widget:
        box = Gtk.Box(orientation=Gtk.Orientation.VERTICAL, spacing=24, margin_top=24, margin_bottom=24,
                      margin_start=12, margin_end=12)
        box.append(_label(strings.START_TITLE, "title-1"))
        group = Adw.PreferencesGroup()
        self.mode_rows: dict[Mode, Adw.ActionRow] = {}
        for mode, title, subtitle, icon in (
            (Mode.MIGRATE, strings.MODE_MIGRATE, strings.MODE_MIGRATE_SUBTITLE, "computer-symbolic"),
            (Mode.WRITE, strings.MODE_WRITE, strings.MODE_WRITE_SUBTITLE, "media-removable-symbolic"),
        ):
            row = Adw.ActionRow(title=title, subtitle=subtitle, activatable=True)
            row.add_prefix(Gtk.Image(icon_name=icon, icon_size=Gtk.IconSize.LARGE))
            row.add_suffix(Gtk.Image(icon_name="go-next-symbolic"))
            row.connect("activated", lambda _row, m=mode: self.modes.set(m))
            group.add(row)
            self.mode_rows[mode] = row
        box.append(group)
        header = Adw.HeaderBar()
        header.pack_end(_menu_button())
        view = Adw.ToolbarView(content=_scrolled(box))
        view.add_top_bar(header)
        return view

    def _build_choose(self) -> Adw.NavigationPage:
        self.choose_stack = Gtk.Stack(transition_type=Gtk.StackTransitionType.CROSSFADE)

        self.choose_stack.add_named(_loading(strings.CATALOG_LOADING), "loading")

        box = Gtk.Box(orientation=Gtk.Orientation.VERTICAL, spacing=18, margin_top=24, margin_bottom=24,
                      margin_start=12, margin_end=12)
        box.append(_label(strings.CHOOSE_TITLE, "title-1"))
        box.append(_label(strings.CHOOSE_DESCRIPTION, "dim-label"))

        self.desktop_flow = Gtk.FlowBox(
            selection_mode=Gtk.SelectionMode.SINGLE, homogeneous=True, min_children_per_line=2,
            max_children_per_line=3, column_spacing=12, row_spacing=12, activate_on_single_click=True,
        )
        self.desktop_flow.connect("selected-children-changed", self._on_desktop_selected)
        box.append(self.desktop_flow)

        group = Adw.PreferencesGroup(title=strings.BASE_GROUP)
        self.base_row = Adw.ComboRow(title=strings.BASE_ROW, model=Gtk.StringList())
        group.add(self.base_row)
        box.append(group)

        buttons = Gtk.Box(spacing=12, halign=Gtk.Align.CENTER, margin_top=12, margin_bottom=12)
        self.continue_button = _pill(strings.CONTINUE, "suggested-action")
        self.continue_button.connect("clicked", lambda *_: self._continue())
        buttons.append(self.continue_button)
        self.choose_stack.add_named(_scrolled(box), "content")

        page, header = _page("choose", strings.APP_NAME, self.choose_stack, can_pop=False)
        self.choose_view: Adw.ToolbarView = page.get_child()
        self.choose_view.add_bottom_bar(buttons)
        self.choose_view.set_reveal_bottom_bars(False)
        header.pack_start(_start_button(self.modes))
        header.pack_end(_menu_button((strings.OPEN_REQUEST, "win.open-request")))
        return page

    def _build_destination(self) -> Adw.NavigationPage:
        box = Gtk.Box(orientation=Gtk.Orientation.VERTICAL, spacing=24, margin_top=24, margin_bottom=24,
                      margin_start=12, margin_end=12)
        self.drives_group = Adw.PreferencesGroup(
            title=strings.DRIVES_GROUP, description=strings.DRIVES_GROUP_DESCRIPTION
        )
        self.no_drives_row = Adw.ActionRow(title=strings.NO_DRIVES_TITLE, subtitle=strings.NO_DRIVES_SUBTITLE)
        self.no_drives_row.add_prefix(Gtk.Image(icon_name="media-removable-symbolic"))
        self.no_drives_row.add_suffix(Adw.Spinner(valign=Gtk.Align.CENTER))
        self.drives_group.add(self.no_drives_row)
        box.append(self.drives_group)

        save_group = Adw.PreferencesGroup(title=strings.SAVE_GROUP)
        self.save_row = Adw.ActionRow(title=strings.SAVE_ISO, subtitle=strings.SAVE_ISO_SUBTITLE, activatable=True)
        self.save_row.add_prefix(Gtk.Image(icon_name="document-save-symbolic"))
        self.save_row.add_suffix(Gtk.Image(icon_name="go-next-symbolic"))
        self.save_row.connect("activated", lambda *_: self._choose_save_path())
        save_group.add(self.save_row)
        box.append(save_group)

        self.destination_title = Adw.WindowTitle(title=strings.DESTINATION_TITLE)
        page, header = _page("destination", strings.DESTINATION_TITLE, _scrolled(box))
        header.set_title_widget(self.destination_title)
        return page

    def _build_progress(self) -> Adw.NavigationPage:
        box = Gtk.Box(orientation=Gtk.Orientation.VERTICAL, spacing=12, valign=Gtk.Align.CENTER,
                      margin_start=24, margin_end=24, margin_top=24, margin_bottom=24)
        self.stage_label = _label("", "title-1")
        self.source_label = _label("", "dim-label")
        self.progress_bar = Gtk.ProgressBar(margin_top=18)
        self.percent_label = _label("", "numeric", "dim-label")
        self.detail_label = _label("", "numeric")
        self.hint_label = _label("", "caption", "dim-label")
        # Wraps to a second line when the window is narrow or a translation is long.
        self.parts_box = Adw.WrapBox(child_spacing=18, line_spacing=6,
                                     halign=Gtk.Align.CENTER, margin_top=18)
        self.part_marks: dict[Part, Gtk.Stack] = {}
        self.part_items: dict[Part, Gtk.Box] = {}
        self.part_labels: dict[Part, Gtk.Label] = {}
        for part, text in _PART_LABELS.items():
            mark = Gtk.Stack()
            mark.add_css_class("stage-mark")
            # The marks are decoration: the label's accessible description
            # carries the state for a screen reader.
            for glyph, css, name in (("✓", "success", "done"), ("●", "accent", "now"), ("○", "dim-label", "todo")):
                glyph_label = Gtk.Label(label=glyph, accessible_role=Gtk.AccessibleRole.PRESENTATION)
                glyph_label.add_css_class(css)
                mark.add_named(glyph_label, name)
            label = _label(text, wrap=False)
            item = Gtk.Box(spacing=6)
            item.append(mark)
            item.append(label)
            self.parts_box.append(item)
            self.part_marks[part] = mark
            self.part_items[part] = item
            self.part_labels[part] = label
        self.cancel_button = _pill(strings.CANCEL)
        self.cancel_button.set_margin_top(18)
        self.cancel_button.connect("clicked", lambda *_: self.controller.cancel())
        for widget in (self.stage_label, self.source_label, self.progress_bar, self.percent_label,
                       self.detail_label, self.hint_label, self.parts_box, self.cancel_button):
            box.append(widget)
        page, _header = _page("progress", strings.APP_NAME, Adw.Clamp(maximum_size=480, child=box), can_pop=False)
        return page

    def _build_done(self) -> Adw.NavigationPage:
        buttons = Gtk.Box(orientation=Gtk.Orientation.VERTICAL, spacing=12, halign=Gtk.Align.CENTER)
        self.docs_link = Gtk.LinkButton(uri=strings.INSTALL_DOCS_URL, label=strings.INSTALL_DOCS)
        self.show_file_button = _pill(strings.SHOW_IN_FILES)
        self.show_file_button.connect("clicked", lambda *_: self._show_in_files())
        start_over = _pill(strings.START_OVER, "suggested-action")
        start_over.connect("clicked", lambda *_: self.flow.start_over())
        for widget in (self.docs_link, self.show_file_button, start_over):
            buttons.append(widget)
        self.done_status = Adw.StatusPage(icon_name="emblem-ok-symbolic", child=buttons)
        self.done_status.add_css_class("done-page")
        page, _header = _page("done", strings.APP_NAME, self.done_status, can_pop=False)
        return page

    def _build_error(self) -> Adw.NavigationPage:
        buttons = Gtk.Box(orientation=Gtk.Orientation.VERTICAL, spacing=12, halign=Gtk.Align.CENTER)
        self.retry_button = _pill(strings.TRY_AGAIN)
        self.retry_button.connect("clicked", lambda *_: self.flow.retry())
        self.choose_another_button = _pill(strings.CHOOSE_ANOTHER, "suggested-action")
        self.choose_another_button.connect("clicked", lambda *_: self.flow.choose_another())
        details = _pill(strings.SHOW_DETAILS)
        details.connect("clicked", lambda *_: self.show_details())
        for widget in (self.choose_another_button, self.retry_button, details):
            buttons.append(widget)
        self.error_status = Adw.StatusPage(icon_name="dialog-error-symbolic", child=buttons)
        page, _header = _page("error", strings.APP_NAME, self.error_status, can_pop=False)
        return page

    # -- rendering ---------------------------------------------------
    def _render_mode(self, mode: Mode) -> None:
        self.mode_stack.set_visible_child_name(mode.value)
        if mode is Mode.MIGRATE:
            self.migrate.controller.enter()

    def _navigate(self, tags: list[str]) -> None:
        _navigate(self.nav, self.pages, tags)

    def _render(self, flow: Flow) -> None:
        step = flow.step
        entering = step is not self._rendered_step
        self._rendered_step = step
        if entering and step is Step.LOADING:
            self.controller.load_catalog()
        self.controller.watch_drives(step is Step.DESTINATION)

        if step is Step.LOADING:
            self.choose_stack.set_visible_child_name("loading")
            self.choose_view.set_reveal_bottom_bars(False)
        elif step is Step.CHOOSE and entering:
            self._fill_choose()
        elif step is Step.DESTINATION:
            self.destination_title.set_subtitle(flow.source.label if flow.source else "")
            if flow.source is not None and flow.source.cell:
                self.drives_group.set_description(
                    strings.CELL_IMAGE.format(image=flow.source.cell_text))
            else:
                self.drives_group.set_description(strings.DRIVES_GROUP_DESCRIPTION)
            if flow.source != self._rendered_source:
                self._rendered_source = flow.source
                self._show_on_choose(flow.source)
                if self.confirm_dialog is not None:
                    # A link changed the system under an open "Erase?": that
                    # answer was for the previous one.
                    self.confirm_dialog.force_close()
                    self.confirm_dialog = None
        elif step is Step.PROGRESS:
            self._render_progress()
        elif step is Step.DONE and entering:
            self._render_done()
        elif step is Step.ERROR:
            self._render_error()
        self._set_pulsing(step is Step.PROGRESS and flow.fraction is None)
        self._navigate(_STEP_PAGES[step])

        notice = flow.take_notice()
        if notice is not None:
            self.toasts.add_toast(Adw.Toast(title=_NOTICES[notice]))

    def _show_on_choose(self, source: Source | None) -> None:
        """Mirror a linked target on step 1, so Back shows what was picked
        (when step 1 offers it: a host-platform standard/generic target)."""
        catalog = self.flow.catalog
        target = catalog.target(source.target_id) if catalog and source and source.target_id else None
        if target is None or target.desktop not in self._desktop_ids:
            return
        if catalog.target_for(target.base, target.desktop, self.platform) != target:
            return
        self.select_desktop(target.desktop)
        self.base_row.set_selected(self._base_ids.index(target.base))

    def _fill_choose(self) -> None:
        catalog = self.flow.catalog
        if self.desktop_flow.get_child_at_index(0) is None and catalog is not None:
            desktops = catalog.desktops_for(self.platform)
            self._desktop_ids = [d.id for d in desktops]
            for desktop in desktops:
                card = Gtk.Box(orientation=Gtk.Orientation.VERTICAL, spacing=6)
                card.add_css_class("card")
                card.add_css_class("desktop-card")
                card.append(_label(desktop.label, "heading", xalign=0))
                card.append(_label(desktop.description, "dim-label", xalign=0))
                self.desktop_flow.append(card)
            default = catalog.default_desktop(self.platform)
            if default is None:
                self.continue_button.set_sensitive(False)
                self.toasts.add_toast(Adw.Toast(title=strings.NO_TARGETS_FOR_HOST))
            else:
                self.desktop_flow.select_child(self.desktop_flow.get_child_at_index(self._desktop_ids.index(default)))
        self.choose_stack.set_visible_child_name("content")
        self.choose_view.set_reveal_bottom_bars(True)

    def selected_desktop(self) -> str | None:
        selected = self.desktop_flow.get_selected_children()
        return self._desktop_ids[selected[0].get_index()] if selected else None

    def select_desktop(self, desktop_id: str) -> None:
        self.desktop_flow.select_child(self.desktop_flow.get_child_at_index(self._desktop_ids.index(desktop_id)))

    def _on_desktop_selected(self, *_args) -> None:
        catalog, desktop = self.flow.catalog, self.selected_desktop()
        if catalog is None or desktop is None:
            return
        previous = self._base_ids[self.base_row.get_selected()] if self._base_ids else None
        bases = catalog.bases_for(desktop, self.platform)
        self._base_ids = [b.id for b in bases]
        self.base_row.set_model(Gtk.StringList.new([b.label for b in bases]))
        keep = catalog.default_base_for(desktop, self.platform, keep=previous)
        if keep is not None:
            self.base_row.set_selected(self._base_ids.index(keep))
        self.continue_button.set_sensitive(bool(bases))

    def _render_drives(self, drives: list[DriveChoice]) -> None:
        for row in self._drive_rows:
            self.drives_group.remove(row)
        self._drive_rows = []
        self.no_drives_row.set_visible(not drives)
        for choice in drives:
            row = Adw.ActionRow(title=GLib.markup_escape_text(choice.label), activatable=True)
            kind = f"{format_size(choice.size_bytes)} · {strings.DRIVE_BUS.get(choice.drive.bus, strings.DRIVE_BUS['other'])}"
            row.set_subtitle(GLib.markup_escape_text(f"{choice.summary}\n{kind}" if choice.summary else kind))
            row.add_prefix(Gtk.Image(icon_name="media-removable-symbolic"))
            row.add_suffix(Gtk.Image(icon_name="go-next-symbolic"))
            row.connect("activated", lambda _row, c=choice: self.confirm_erase(c))
            self.drives_group.add(row)
            self._drive_rows.append(row)

    def _render_progress(self) -> None:
        flow = self.flow
        self.stage_label.set_label(_STAGE_LABELS[flow.stage])
        self.source_label.set_label(flow.source.label if flow.source else "")
        fraction = flow.fraction
        if fraction is not None:
            self.progress_bar.set_fraction(fraction)
        # The build has no single percentage: its phases each count their
        # own steps. Name the phase instead.
        building = flow.stage is Stage.BUILDING
        show_percent = fraction is not None and not building
        self.percent_label.set_label(strings.PROGRESS_PERCENT.format(percent=int(fraction * 100)) if show_percent else "")
        self.detail_label.set_label(self._progress_detail())
        if building:
            self.hint_label.set_label(strings.BUILD_HINT)
        elif isinstance(flow.destination, FileDestination):
            self.hint_label.set_label(strings.PROGRESS_SAVE.format(path=flow.destination.path))
        else:
            self.hint_label.set_label(strings.PROGRESS_KEEP_PLUGGED)
        parts = flow.parts
        now = parts.index(flow.part) if flow.part in parts else -1
        for part, item in self.part_items.items():
            item.set_visible(part in parts)
            if part not in parts:
                continue
            index = parts.index(part)
            state = "done" if index < now else "now" if index == now else "todo"
            self.part_marks[part].set_visible_child_name(state)
            if state == "now":
                self.part_labels[part].add_css_class("heading")
            else:
                self.part_labels[part].remove_css_class("heading")
            state_text = strings.PART_DONE if state == "done" else strings.PART_NOW if state == "now" else None
            item.set_tooltip_text(state_text)
            if state_text:
                self.part_labels[part].update_property([Gtk.AccessibleProperty.DESCRIPTION], [state_text])
            else:
                self.part_labels[part].reset_property(Gtk.AccessibleProperty.DESCRIPTION)
        self.cancel_button.set_sensitive(flow.stage is not Stage.CANCELLING)

    def _progress_detail(self) -> str:
        """The line under the bar: the build phase, or how much is
        downloaded and about how long it takes."""
        flow, progress = self.flow, self.flow.progress
        step = flow.build_step
        if step is not None:
            number, count, phase = step
            return strings.PROGRESS_STEP.format(current=number, total=count, name=strings.BUILD_PHASES[phase])
        if flow.stage is not Stage.DOWNLOADING or progress is None or progress.total <= 0 or progress.unit != "bytes":
            return ""
        parts = [strings.PROGRESS_BYTES.format(current=format_size(progress.current), total=format_size(progress.total))]
        seconds = flow.seconds_left
        if seconds is not None:
            parts.append(strings.TIME_LEFT_SOON if seconds < 60 else strings.time_left(round(seconds / 60)))
        return " · ".join(parts)

    def _set_pulsing(self, pulsing: bool) -> None:
        if pulsing and not self._pulse_id:
            self._pulse_id = GLib.timeout_add(120, self._pulse)
        elif not pulsing and self._pulse_id:
            GLib.source_remove(self._pulse_id)
            self._pulse_id = 0

    def _pulse(self) -> bool:
        self.progress_bar.pulse()
        return GLib.SOURCE_CONTINUE

    def _render_done(self) -> None:
        if isinstance(self.flow.destination, FileDestination):
            self.done_status.set_title(strings.DONE_FILE_TITLE)
            self.done_status.set_description(
                strings.DONE_FILE_BODY.format(path=GLib.markup_escape_text(self.flow.destination.path))
            )
            self.docs_link.set_visible(False)
            self.show_file_button.set_visible(True)
        else:
            self.done_status.set_title(strings.DONE_DRIVE_TITLE)
            self.done_status.set_description(strings.DONE_DRIVE_BODY)
            self.docs_link.set_visible(True)
            self.show_file_button.set_visible(False)

    def _render_error(self) -> None:
        error = self.flow.error
        title, body = error_text(error)
        self.error_status.set_title(title)
        self.error_status.set_description(GLib.markup_escape_text(body))
        # A stale image does not get better on a retry right away.
        mismatch = error is not None and error.kind == "image-mismatch"
        self.choose_another_button.set_visible(mismatch)
        if mismatch:
            self.retry_button.remove_css_class("suggested-action")
        else:
            self.retry_button.add_css_class("suggested-action")

    def _on_popped(self, _nav, page) -> None:
        if page.get_tag() == "destination" and self.flow.step is Step.DESTINATION:
            self.flow.back()

    def _on_close_request(self, _window) -> bool:
        """Ask before quitting mid-build/write or mid-migration; True keeps
        the window open."""
        if self._quit_confirmed:
            return False
        if self.migrate.flow.busy:
            body = strings.MIGRATE_QUIT_BODY
        elif self.flow.step is Step.PROGRESS:
            body = strings.QUIT_BODY
        else:
            return False
        dialog = Adw.AlertDialog(heading=strings.QUIT_HEADING, body=body)
        dialog.add_response("keep", strings.QUIT_KEEP)
        dialog.add_response("quit", strings.QUIT)
        dialog.set_response_appearance("quit", Adw.ResponseAppearance.DESTRUCTIVE)
        dialog.set_default_response("keep")
        dialog.set_close_response("keep")

        def responded(_dialog, response):
            if response == "quit":
                self._quit_confirmed = True
                self.close()

        dialog.connect("response", responded)
        self.quit_dialog = dialog
        dialog.present(self)
        return True

    # -- actions -----------------------------------------------------
    def _continue(self) -> None:
        catalog, desktop = self.flow.catalog, self.selected_desktop()
        if catalog is None or desktop is None or not self._base_ids:
            return
        target = catalog.target_for(self._base_ids[self.base_row.get_selected()], desktop, self.platform)
        if target is not None:
            self.flow.choose(Source.from_target(catalog, target))

    def _open_request(self) -> None:
        dialog = Gtk.FileDialog(title=strings.OPEN_REQUEST_TITLE, modal=True)
        json_filter = Gtk.FileFilter(name=strings.REQUEST_FILTER)
        json_filter.add_mime_type("application/json")
        json_filter.add_pattern("*.json")
        filters = Gio.ListStore.new(Gtk.FileFilter)
        filters.append(json_filter)
        dialog.set_filters(filters)

        def opened(dlg, res):
            try:
                gfile = dlg.open_finish(res)
            except GLib.Error:
                return  # dismissed
            self.open_request(gfile.get_path())

        dialog.open(self, None, opened)

    def open_request(self, path: str | None) -> None:
        try:
            if not path:
                raise ValueError("no local path")
            with open(path, encoding="utf-8") as fh:
                source = Source.from_request(path, json.load(fh))
        except (OSError, ValueError) as exc:
            self.controller.details.append(f"{path}: {exc}")
            self.toasts.add_toast(Adw.Toast(title=strings.REQUEST_UNREADABLE))
            return
        self.flow.choose(source)

    def confirm_erase(self, choice: DriveChoice) -> None:
        source = self.flow.source
        body = strings.ERASE_BODY_CONTENTS.format(summary=choice.summary) if choice.summary else strings.ERASE_BODY
        if source is not None and source.cell:
            body = f"{body} {strings.ERASE_CELL.format(image=source.cell_text)}"
        dialog = Adw.AlertDialog(
            heading=strings.ERASE_HEADING.format(name=choice.label, size=format_size(choice.size_bytes)),
            body=body,
        )
        dialog.add_response("cancel", strings.CANCEL)
        dialog.add_response("erase", strings.ERASE)
        dialog.set_response_appearance("erase", Adw.ResponseAppearance.DESTRUCTIVE)
        dialog.set_default_response("cancel")
        dialog.set_close_response("cancel")

        def responded(_dialog, response):
            self.confirm_dialog = None
            if response == "erase" and self.flow.step is Step.DESTINATION:
                self.controller.start(DriveDestination(choice.drive, choice.label))

        dialog.connect("response", responded)
        self.confirm_dialog = dialog
        dialog.present(self)

    def _choose_save_path(self) -> None:
        source = self.flow.source
        dialog = Gtk.FileDialog(title=strings.SAVE_DIALOG_TITLE, modal=True,
                                initial_name=source.save_name if source else "tunaos.iso")
        downloads = GLib.get_user_special_dir(GLib.UserDirectory.DIRECTORY_DOWNLOAD)
        if downloads:
            dialog.set_initial_folder(Gio.File.new_for_path(downloads))

        def saved(dlg, res):
            try:
                gfile = dlg.save_finish(res)
            except GLib.Error:
                return  # dismissed
            if gfile.get_path():
                self.save_to(gfile.get_path())

        dialog.save(self, None, saved)

    def save_to(self, path: str) -> None:
        if self.flow.step is Step.DESTINATION:
            self.controller.start(FileDestination(path))

    def _show_in_files(self) -> None:
        if isinstance(self.flow.destination, FileDestination):
            launcher = Gtk.FileLauncher(file=Gio.File.new_for_path(self.flow.destination.path))
            launcher.open_containing_folder(self, None, None)

    def show_details(self, lines: list[str] | None = None) -> None:
        text = "\n".join(self.controller.details if lines is None else lines) or "—"
        buffer = Gtk.TextBuffer(text=text)
        view = Gtk.TextView(buffer=buffer, editable=False, monospace=True, wrap_mode=Gtk.WrapMode.WORD_CHAR,
                            top_margin=12, bottom_margin=12, left_margin=12, right_margin=12)
        header = Adw.HeaderBar()
        copy = Gtk.Button(icon_name="edit-copy-symbolic", tooltip_text=strings.COPY)

        def copy_text(*_):
            self.get_clipboard().set(text)
            self.toasts.add_toast(Adw.Toast(title=strings.COPIED))

        copy.connect("clicked", copy_text)
        header.pack_start(copy)
        toolbar = Adw.ToolbarView(content=Gtk.ScrolledWindow(child=view, vexpand=True))
        toolbar.add_top_bar(header)
        dialog = Adw.Dialog(title=strings.DETAILS_TITLE, child=toolbar, content_width=640, content_height=420)
        dialog.connect("closed", lambda *_: setattr(self, "details_dialog", None))
        self.details_dialog = dialog
        dialog.present(self)


_MIGRATE_PAGES = {
    MigrateStep.PROBING: ["m-start"],
    MigrateStep.UNAVAILABLE: ["m-start"],
    MigrateStep.CHOOSE: ["m-start"],
    MigrateStep.CHECKING: ["m-start", "m-review"],
    MigrateStep.REVIEW: ["m-start", "m-review"],
    MigrateStep.CONFIRM: ["m-start", "m-review", "m-confirm"],
    MigrateStep.RUNNING: ["m-running"],
    MigrateStep.DONE: ["m-done"],
    MigrateStep.FAILED: ["m-failed"],
}


class MigratePages:
    """The "Move this computer to Bluefin" pages, rendered from MigrateFlow.
    Tool output stays under "Technical details" and "Show details"."""

    def __init__(self, window: MainWindow, flow: MigrateFlow, controller: MigrateController) -> None:
        self.window = window
        self.flow = flow
        self.controller = controller
        self._rendered_step: MigrateStep | None = None
        self._rendered_offers: list[Offer] | None = None
        self.offer_rows: list[Adw.ActionRow] = []  # in flow.visible_offers order
        self._offer_groups: list[Adw.PreferencesGroup] = []  # the group of each offer row
        self.nav = Adw.NavigationView()
        self.pages = {
            "m-start": self._build_start(),
            "m-review": self._build_review(),
            "m-confirm": self._build_confirm(),
            "m-running": self._build_running(),
            "m-done": self._build_done(),
            "m-failed": self._build_failed(),
        }
        for page in self.pages.values():
            self.nav.add(page)
        self.nav.replace([self.pages["m-start"]])
        self.nav.connect("popped", self._on_popped)
        flow.connect(self._render)
        flow.connect_log(self._append_log)
        self._render(flow)

    # -- page construction -------------------------------------------
    def _build_start(self) -> Adw.NavigationPage:
        self.start_stack = Gtk.Stack(transition_type=Gtk.StackTransitionType.CROSSFADE)
        self.start_stack.add_named(_loading(strings.MIGRATE_PROBING), "probing")

        buttons = Gtk.Box(orientation=Gtk.Orientation.VERTICAL, spacing=12, halign=Gtk.Align.CENTER)
        self.write_instead_button = _pill(strings.MODE_WRITE, "suggested-action")
        self.write_instead_button.connect("clicked", lambda *_: self.window.modes.set(Mode.WRITE))
        self.probe_again_button = _pill(strings.TRY_AGAIN)
        self.probe_again_button.connect("clicked", lambda *_: self.controller.probe())
        buttons.append(self.write_instead_button)
        buttons.append(self.probe_again_button)
        self.unavailable_status = Adw.StatusPage(
            icon_name="computer-symbolic", title=strings.MIGRATE_UNAVAILABLE_TITLE, child=buttons)
        self.start_stack.add_named(self.unavailable_status, "unavailable")

        box = Gtk.Box(orientation=Gtk.Orientation.VERTICAL, spacing=18, margin_top=24, margin_bottom=24,
                      margin_start=12, margin_end=12)
        # After a package host switched: the way back, above the offers.
        self.go_back_group = Adw.PreferencesGroup(visible=False)
        self.go_back_row = Adw.ActionRow(subtitle=strings.MIGRATE_GO_BACK_SUBTITLE, activatable=True)
        self.go_back_row.add_prefix(Gtk.Image(icon_name="edit-undo-symbolic"))
        self.go_back_row.add_suffix(Gtk.Image(icon_name="go-next-symbolic"))
        self.go_back_row.connect("activated", lambda *_: self.confirm_go_back())
        self.go_back_group.add(self.go_back_row)
        self.remove_row = Adw.ActionRow(subtitle=strings.MIGRATE_REMOVE_SUBTITLE, activatable=True)
        self.remove_row.add_prefix(Gtk.Image(icon_name="user-trash-symbolic"))
        self.remove_row.add_suffix(Gtk.Image(icon_name="go-next-symbolic"))
        self.remove_row.connect("activated", lambda *_: self.confirm_remove())
        self.go_back_group.add(self.remove_row)
        box.append(self.go_back_group)
        box.append(_label(strings.MIGRATE_CHOOSE_TITLE, "title-1"))
        box.append(_label(strings.MIGRATE_CHOOSE_DESCRIPTION, "dim-label"))
        self.offers_group = Adw.PreferencesGroup()
        self.no_offers_row = Adw.ActionRow(title=strings.MIGRATE_NO_OFFERS)
        self.offers_group.add(self.no_offers_row)
        box.append(self.offers_group)
        self.experimental_group = Adw.PreferencesGroup(
            title=strings.MIGRATE_EXPERIMENTAL, description=strings.MIGRATE_EXPERIMENTAL_DESCRIPTION)
        box.append(self.experimental_group)
        self.start_stack.add_named(_scrolled(box), "choose")

        page, header = _page("m-start", strings.MIGRATE_PAGE_TITLE, self.start_stack, can_pop=False)
        header.pack_start(_start_button(self.window.modes))
        header.pack_end(_menu_button())
        return page

    def _build_review(self) -> Adw.NavigationPage:
        self.review_stack = Gtk.Stack(transition_type=Gtk.StackTransitionType.CROSSFADE)
        self.checking_status = _loading()
        self.review_stack.add_named(self.checking_status, "checking")

        box = Gtk.Box(orientation=Gtk.Orientation.VERTICAL, spacing=24, margin_top=24, margin_bottom=24,
                      margin_start=12, margin_end=12)
        verdict_group = Adw.PreferencesGroup()
        self.verdict_row = Adw.ActionRow()
        self.verdict_icon = Gtk.Image()
        self.verdict_row.add_prefix(self.verdict_icon)
        verdict_group.add(self.verdict_row)
        box.append(verdict_group)

        self.summary_group = Adw.PreferencesGroup(title=strings.MIGRATE_PLAN_TITLE)
        self.summary_rows: list[Adw.ActionRow] = []
        for icon in ("folder-symbolic", "view-app-grid-symbolic", "system-reboot-symbolic", "edit-undo-symbolic"):
            row = Adw.ActionRow()
            row.add_prefix(Gtk.Image(icon_name=icon))
            self.summary_group.add(row)
            self.summary_rows.append(row)
        box.append(self.summary_group)
        self.plan_error = _label("", "error", xalign=0)
        box.append(self.plan_error)

        self.technical_label = _label("", "monospace", "caption", xalign=0)
        self.technical_label.set_selectable(True)
        self.technical_label.set_margin_top(6)
        self.technical = _expander(strings.TECHNICAL_DETAILS, self.technical_label)
        box.append(self.technical)
        self.review_stack.add_named(_scrolled(box), "review")

        self.review_continue = _pill(strings.CONTINUE, "suggested-action")
        self.review_continue.set_margin_top(12)
        self.review_continue.set_margin_bottom(12)
        self.review_continue.connect("clicked", lambda *_: self.flow.proceed())
        self.review_title = Adw.WindowTitle()
        page, header = _page("m-review", strings.MIGRATE_PAGE_TITLE, self.review_stack)
        header.set_title_widget(self.review_title)
        self.review_page = page
        view: Adw.ToolbarView = page.get_child()
        view.add_bottom_bar(self.review_continue)
        return page

    def _build_confirm(self) -> Adw.NavigationPage:
        box = Gtk.Box(orientation=Gtk.Orientation.VERTICAL, spacing=24, margin_top=24, margin_bottom=24,
                      margin_start=12, margin_end=12)
        self.confirm_body = _label("")
        box.append(self.confirm_body)
        group = Adw.PreferencesGroup()
        self.confirm_entry = Adw.EntryRow(title=strings.MIGRATE_CONFIRM_ENTRY)
        self.confirm_entry.connect("changed", lambda *_: self._update_confirm())
        self.confirm_entry.connect("entry-activated", lambda *_: self.start())
        group.add(self.confirm_entry)
        box.append(group)
        self.start_button = _pill("", "destructive-action")
        self.start_button.connect("clicked", lambda *_: self.start())
        box.append(self.start_button)
        page, _header = _page("m-confirm", strings.MIGRATE_CONFIRM_TITLE, _scrolled(box))
        return page

    def _build_running(self) -> Adw.NavigationPage:
        box = Gtk.Box(orientation=Gtk.Orientation.VERTICAL, spacing=12, margin_start=24, margin_end=24,
                      margin_top=24, margin_bottom=12)
        self.running_label = _label("", "title-1")
        box.append(self.running_label)
        self.running_bar = Gtk.ProgressBar(margin_top=18)
        box.append(self.running_bar)
        stage_row = Gtk.Box(spacing=6, halign=Gtk.Align.CENTER)
        stage_row.append(Adw.Spinner())
        self.running_stage = _label("", "numeric")
        stage_row.append(self.running_stage)
        box.append(stage_row)
        box.append(_label(strings.MIGRATE_RUNNING_HINT, "caption", "dim-label"))
        self.log_buffer = Gtk.TextBuffer()
        self.log_view = Gtk.TextView(buffer=self.log_buffer, editable=False, monospace=True,
                                     wrap_mode=Gtk.WrapMode.WORD_CHAR, top_margin=12, bottom_margin=12,
                                     left_margin=12, right_margin=12)
        self._log_end = self.log_buffer.create_mark("end", self.log_buffer.get_end_iter(), False)
        scroller = Gtk.ScrolledWindow(child=self.log_view, vexpand=True, height_request=200, margin_top=6)
        scroller.add_css_class("card")
        self.log_expander = _expander(strings.SHOW_DETAILS, scroller)
        self.log_expander.set_margin_top(18)
        box.append(self.log_expander)
        page, _header = _page("m-running", strings.MIGRATE_PAGE_TITLE, Adw.Clamp(maximum_size=600, child=box),
                              can_pop=False)
        return page

    def _build_done(self) -> Adw.NavigationPage:
        buttons = Gtk.Box(orientation=Gtk.Orientation.VERTICAL, spacing=12, halign=Gtk.Align.CENTER)
        reboot = _pill(strings.MIGRATE_REBOOT, "suggested-action")
        reboot.connect("clicked", lambda *_: self.controller.reboot())
        self.restart_later_button = _pill(strings.MIGRATE_RESTART_LATER)
        self.restart_later_button.connect("clicked", lambda *_: self.window.close())
        buttons.append(reboot)
        buttons.append(self.restart_later_button)
        self.done_status = Adw.StatusPage(icon_name="emblem-ok-symbolic", title=strings.MIGRATE_DONE_TITLE,
                                          child=buttons)
        self.done_status.add_css_class("done-page")
        page, _header = _page("m-done", strings.MIGRATE_PAGE_TITLE, self.done_status, can_pop=False)
        return page

    def _build_failed(self) -> Adw.NavigationPage:
        box = Gtk.Box(orientation=Gtk.Orientation.VERTICAL, spacing=12, halign=Gtk.Align.CENTER)
        self.failed_retry = _pill(strings.TRY_AGAIN, "suggested-action")
        self.failed_retry.connect("clicked", lambda *_: self.controller.retry())
        other = _pill(strings.MIGRATE_OTHER_SYSTEM)
        other.connect("clicked", lambda *_: self.controller.back())
        details = _pill(strings.SHOW_DETAILS)
        details.connect("clicked", lambda *_: self.window.show_details(self.controller.details))
        for widget in (self.failed_retry, other, details):
            box.append(widget)
        self.failed_reason = _label("", "monospace", "caption")
        self.failed_reason.set_selectable(True)
        self.failed_technical = _expander(strings.TECHNICAL_DETAILS, self.failed_reason)
        self.failed_technical.set_halign(Gtk.Align.CENTER)
        self.failed_technical.set_margin_top(12)
        box.append(self.failed_technical)
        self.failed_status = Adw.StatusPage(icon_name="dialog-error-symbolic", child=box)
        page, _header = _page("m-failed", strings.MIGRATE_PAGE_TITLE, self.failed_status, can_pop=False)
        return page

    # -- rendering ---------------------------------------------------
    def _render(self, flow: MigrateFlow) -> None:
        step = flow.step
        entering = step is not self._rendered_step
        self._rendered_step = step
        name = flow.selected.title if flow.selected else ""
        if step is MigrateStep.PROBING:
            self.start_stack.set_visible_child_name("probing")
        elif step is MigrateStep.UNAVAILABLE:
            self.unavailable_status.set_description(GLib.markup_escape_text(flow.unavailable_message))
            self.probe_again_button.set_visible(flow.unavailable is Unavailable.PERMISSION)
            self.start_stack.set_visible_child_name("unavailable")
        elif step is MigrateStep.CHOOSE:
            self.go_back_group.set_visible(flow.way_back_to is not None)
            self.go_back_row.set_title(GLib.markup_escape_text(flow.go_back_title))
            self.go_back_row.set_sensitive(not flow.busy)
            self.remove_row.set_title(GLib.markup_escape_text(flow.remove_title))
            self.remove_row.set_sensitive(not flow.busy)
            self._fill_offers(flow.visible_offers)
            self.start_stack.set_visible_child_name("choose")
        elif step is MigrateStep.CHECKING:
            self.review_title.set_title(name)
            self.review_title.set_subtitle(flow.selected.subtitle)
            self.review_page.set_title(name)
            self.checking_status.set_title(strings.MIGRATE_CHECKING.format(name=name))
            self.review_stack.set_visible_child_name("checking")
            self.review_continue.set_sensitive(False)
        elif step is MigrateStep.REVIEW:
            self._render_review()
        elif step is MigrateStep.CONFIRM and entering:
            self.confirm_body.set_label(strings.MIGRATE_CONFIRM_BODY.format(name=name, word=name))
            self.start_button.set_label(strings.MIGRATE_START.format(name=name))
            self.confirm_entry.set_text("")
            self._update_confirm()
        elif step is MigrateStep.RUNNING:
            if entering:
                self.running_label.set_label(strings.MIGRATE_RUNNING.format(name=name))
                self.log_buffer.set_text("")
                self.log_expander.set_expanded(False)
            stage = strings.MIGRATE_STAGES[flow.run_stage].format(name=name)
            self.running_stage.set_label(
                strings.PROGRESS_STEP.format(current=flow.run_stage + 1, total=RUN_STAGE_COUNT, name=stage))
            self.running_bar.set_fraction(flow.run_stage / RUN_STAGE_COUNT)
        elif step is MigrateStep.DONE:
            body = f"{strings.MIGRATE_DONE_BODY.format(name=name)}\n\n{flow.way_back}"
            self.done_status.set_description(GLib.markup_escape_text(body))
        elif step is MigrateStep.FAILED:
            title, body = flow.failure_text
            self.failed_status.set_title(GLib.markup_escape_text(title))
            self.failed_status.set_description(GLib.markup_escape_text(body))
            self.failed_retry.set_visible(flow.can_retry)
            self.failed_reason.set_label(flow.error)
            self.failed_technical.set_visible(bool(flow.error))
            self.failed_technical.set_expanded(False)
        _navigate(self.nav, self.pages, _MIGRATE_PAGES[step])
        notice = flow.take_notice()
        if notice is not None:
            self.window.toasts.add_toast(Adw.Toast(title=notice))

    def _fill_offers(self, offers: list[Offer]) -> None:
        """Proven systems first; the experimental ones last, in their own
        group and tagged."""
        if offers == self._rendered_offers:
            return
        self._rendered_offers = offers
        for row, group in zip(self.offer_rows, self._offer_groups):
            group.remove(row)
        self.offer_rows = []
        self._offer_groups = []
        self.no_offers_row.set_visible(not offers)
        self.experimental_group.set_visible(any(offer.experimental for offer in offers))
        for offer in offers:
            row = Adw.ActionRow(title=GLib.markup_escape_text(offer.title), activatable=True)
            # The rule's line first, then what the catalog says about it,
            # then the code name in small print.
            subtitle = GLib.markup_escape_text("\n".join(line for line in (offer.subtitle, offer.description) if line))
            if offer.code_name:
                small = f"<small>{GLib.markup_escape_text(offer.code_name)}</small>"
                subtitle = f"{subtitle}\n{small}" if subtitle else small
            row.set_subtitle(subtitle)
            if offer.emoji:
                row.add_prefix(_label(offer.emoji, "title-3", wrap=False))
            if offer.experimental:
                tag = _label(strings.MIGRATE_EXPERIMENTAL, "caption", "tag", wrap=False)
                tag.set_valign(Gtk.Align.CENTER)
                row.add_suffix(tag)
            row.add_suffix(Gtk.Image(icon_name="go-next-symbolic"))
            row.connect("activated", lambda _row, o=offer: self.controller.select(o))
            group = self.experimental_group if offer.experimental else self.offers_group
            group.add(row)
            self.offer_rows.append(row)
            self._offer_groups.append(group)

    def _render_review(self) -> None:
        flow = self.flow
        scan, plan = flow.scan, flow.plan
        name = flow.selected.title if flow.selected else ""
        technical: list[str] = []
        if scan.compatible is None:
            self.verdict_row.set_title(strings.MIGRATE_UNCHECKED)
            plain = scan.error if scan.error == strings.ERROR_HELPER_MISSING else strings.MIGRATE_UNCHECKED_BODY
            self.verdict_row.set_subtitle(GLib.markup_escape_text(plain))
            self.verdict_icon.set_from_icon_name("dialog-warning-symbolic")
            technical.append(scan.error)
        elif scan.compatible:
            self.verdict_row.set_title(strings.MIGRATE_COMPATIBLE)
            self.verdict_row.set_subtitle("")
            self.verdict_icon.set_from_icon_name("emblem-ok-symbolic")
        else:
            self.verdict_row.set_title(strings.MIGRATE_INCOMPATIBLE)
            self.verdict_row.set_subtitle(GLib.markup_escape_text(strings.MIGRATE_INCOMPATIBLE_BODY.format(name=name)))
            self.verdict_icon.set_from_icon_name("dialog-warning-symbolic")
        technical.extend(f"- {reason}" for reason in scan.reasons)
        # What happens to this computer, in plain words; only worth reading
        # when the move can go ahead.
        for row, text in zip(self.summary_rows, flow.summary):
            row.set_title(GLib.markup_escape_text(text.format(name=name)))
        self.summary_group.set_visible(scan.compatible is True and plan.ok)
        self.plan_error.set_label(plan.error if scan.compatible is True else "")
        self.plan_error.set_visible(bool(self.plan_error.get_label()))
        technical.extend(line for line in (plan.text, plan.detail) if line)
        self.technical_label.set_label("\n".join(line for line in technical if line))
        self.technical.set_visible(bool(self.technical_label.get_label()))
        self.technical.set_expanded(False)
        self.review_continue.set_sensitive(flow.can_continue)
        self.review_stack.set_visible_child_name("review")

    def _update_confirm(self) -> None:
        self.start_button.set_sensitive(self.flow.confirmation_matches(self.confirm_entry.get_text()))

    def _append_log(self, line: str) -> None:
        self.log_buffer.insert(self.log_buffer.get_end_iter(), line + "\n")
        self.log_view.scroll_to_mark(self._log_end, 0.0, False, 0.0, 1.0)

    def _on_popped(self, _nav, page) -> None:
        tag, step = page.get_tag(), self.flow.step
        if (tag == "m-review" and step in (MigrateStep.CHECKING, MigrateStep.REVIEW)) or (
                tag == "m-confirm" and step is MigrateStep.CONFIRM):
            self.controller.back()

    # -- actions -----------------------------------------------------
    def confirm_go_back(self) -> None:
        """Ask before going back: it restarts the computer."""
        if self.flow.way_back_to is None or self.flow.busy:
            return
        dialog = Adw.AlertDialog(heading=self.flow.go_back_title, body=strings.MIGRATE_GO_BACK_CONFIRM_BODY)
        dialog.add_response("cancel", strings.CANCEL)
        dialog.add_response("go-back", strings.MIGRATE_GO_BACK_CONFIRM)
        dialog.set_response_appearance("go-back", Adw.ResponseAppearance.DESTRUCTIVE)
        dialog.set_default_response("cancel")
        dialog.set_close_response("cancel")

        def responded(_dialog, response):
            if response == "go-back" and self.flow.step is MigrateStep.CHOOSE:
                self.controller.go_back()

        dialog.connect("response", responded)
        self.go_back_dialog = dialog
        dialog.present(self.window)

    def confirm_remove(self) -> None:
        """Ask before deleting the previous system: it cannot be undone."""
        if self.flow.way_back_to is None or self.flow.busy:
            return
        dialog = Adw.AlertDialog(heading=self.flow.remove_title, body=strings.MIGRATE_REMOVE_CONFIRM_BODY)
        dialog.add_response("cancel", strings.CANCEL)
        dialog.add_response("remove", strings.MIGRATE_REMOVE_CONFIRM)
        dialog.set_response_appearance("remove", Adw.ResponseAppearance.DESTRUCTIVE)
        dialog.set_default_response("cancel")
        dialog.set_close_response("cancel")

        def responded(_dialog, response):
            if response == "remove" and self.flow.step is MigrateStep.CHOOSE:
                self.controller.remove_previous()

        dialog.connect("response", responded)
        self.remove_dialog = dialog
        dialog.present(self.window)

    def start(self) -> None:
        if self.flow.step is MigrateStep.CONFIRM and self.flow.confirmation_matches(self.confirm_entry.get_text()):
            self.controller.start(self.confirm_entry.get_text())


def about(window: Gtk.Window, version: str) -> None:
    dialog = Adw.AboutDialog(
        application_name=strings.APP_NAME, application_icon=APP_ID, version=version,
        website="https://projectbluefin.io", issue_url="https://github.com/projectbluefin/media-writer/issues",
        license_type=Gtk.License.APACHE_2_0,
    )
    dialog.present(window)

