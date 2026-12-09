"""Every user-visible string, in one place for later localization.

Keep jargon off the main path: no "OCI", "bootc", "EROFS", "layer". Tool
output goes under "Technical details" or "Show details", never on the page.
"""

import gettext

_translation = gettext.translation("bluefin-media-writer", fallback=True)
_ = _translation.gettext
ngettext = _translation.ngettext

APP_NAME = _("Bluefin Media Writer")
INSTALL_DOCS_URL = "https://projectbluefin.io/docs"

# Step 1: choose
CATALOG_LOADING = _("Loading the list of systems…")
CHOOSE_TITLE = _("Choose your desktop")
CHOOSE_DESCRIPTION = _("Pick how your computer should look and feel")
BASE_GROUP = _("System")
BASE_ROW = _("Based on")
CONTINUE = _("Continue")
# A menu item: a file that projectbluefin.io saves with the choices made there.
OPEN_REQUEST = _("Open a File From projectbluefin.io…")
OPEN_REQUEST_TITLE = _("Open a file from projectbluefin.io")
# The write-mode system: "Bluefin GNOME · based on Fedora 44".
SOURCE_LABEL = _("Bluefin {desktop} · based on {base}")
REQUEST_FILTER = _("Files from projectbluefin.io")
REQUEST_UNREADABLE = _("The app cannot read that file. Use a file that projectbluefin.io saved.")
NO_TARGETS_FOR_HOST = _("No systems are available for this computer")

# Links from projectbluefin.io (--target / bluefin-media-writer://build?target=)
LINK_INVALID = _("That link could not be read.")
LINK_UNKNOWN_TARGET = _("The system in that link is not available.")
LINK_BUSY = _("Finish or cancel the current job, then open the link again.")

# Step 2: destination
DESTINATION_TITLE = _("Choose a USB Stick")
CELL_IMAGE = _("Installer image: {image}")
DRIVES_GROUP = _("USB Sticks")
DRIVES_GROUP_DESCRIPTION = _("Everything on the USB stick you pick will be erased")
NO_DRIVES_TITLE = _("Plug In a USB Stick")
NO_DRIVES_SUBTITLE = _("It will show up here. 8 GB or larger works best.")
SAVE_GROUP = _("Or")
SAVE_ISO = _("Save the Installer as a File…")
SAVE_ISO_SUBTITLE = _("An ISO file. Write it to a USB stick later with a different app.")
SAVE_DIALOG_TITLE = _("Save the installer file")
ERASE_HEADING = _("Erase {name} ({size})?")
ERASE_BODY = _("Everything on it will be deleted.")
ERASE_BODY_CONTENTS = _("{summary}. Everything on it will be deleted.")
ERASE_CELL = _("The installer image is {image}.")
ERASE = _("Erase")
CANCEL = _("Cancel")
DRIVE_FALLBACK_NAME = _("USB drive")
DRIVE_BUS = {
    "usb": _("USB"),
    "sd": _("SD card"),
    "other": _("Drive"),
}
# What is on a stick: its volume names, then the top-level files and folders
# of the mounted ones ("KINGSTON — contains Photos 2019 and 1 other item").
DRIVE_SUMMARY = _("{labels} — {contents}")
DRIVE_CONTAINS_NOTHING = _("contains no files")
DRIVE_CONTAINS_ONE = _("contains {first}")


def drive_contains_more(first: str, others: int) -> str:
    return ngettext("contains {first} and {count} other item", "contains {first} and {count} other items",
                    others).format(first=first, count=others)


# Step 3: progress
STAGE_PREPARING = _("Getting ready")
STAGE_DOWNLOADING = _("Downloading Bluefin")
STAGE_BUILDING = _("Making the installer")
STAGE_WAITING_PERMISSION = _("Waiting for permission")
STAGE_WRITING = _("Writing to the USB stick")
STAGE_VERIFYING = _("Checking the USB stick")
STAGE_CANCELLING = _("Canceling")
# The stage list on the progress page.
PART_DOWNLOAD = _("Download")
PART_BUILD = _("Build")
PART_WRITE = _("Write")
PART_CHECK = _("Check")
PART_DONE = _("Done")
PART_NOW = _("Now")
BUILD_PHASES = {
    "unpack": _("Unpacking the system"),
    "overlay": _("Adding the live session"),
    "erofs": _("Packing the system"),
    "esp": _("Making the start-up files"),
    "iso": _("Making the installer file"),
}
BUILD_HINT = _("This step can take 10 minutes or more")
PROGRESS_KEEP_PLUGGED = _("Keep the USB stick plugged in until this finishes")
PROGRESS_SAVE = _("Saving to {path}")
PROGRESS_PERCENT = _("{percent}%")
PROGRESS_BYTES = _("{current} of {total}")
PROGRESS_STEP = _("Step {current} of {total}: {name}")
TIME_LEFT_SOON = _("Less than a minute left")


def time_left(minutes: int) -> str:
    return ngettext("About {count} minute left", "About {count} minutes left", minutes).format(count=minutes)


CANCELLED = _("Canceled")

# Step 4: done
DONE_DRIVE_TITLE = _("Your USB stick is ready")
DONE_DRIVE_BODY = _("To install Bluefin, start your computer from the USB stick")
DONE_FILE_TITLE = _("The installer file is saved")
DONE_FILE_BODY = _("Saved to {path}")
SHOW_IN_FILES = _("Show in Files")
INSTALL_DOCS = _("How to Install Bluefin")
START_OVER = _("Make Another")

# Errors
ERROR_TITLE = {
    "network": _("Could not download Bluefin"),
    "storage": _("Not enough space"),
    "permission": _("Permission was not granted"),
    "device-changed": _("The USB stick changed"),
    "verify-mismatch": _("The USB stick did not verify"),
    "image-mismatch": _("This system is being updated"),
    "engine": _("Could not make the installer"),
    "usage": _("Something went wrong"),
}
ERROR_TITLE_FALLBACK = _("Something went wrong")
ERROR_STORAGE_AMOUNTS = _("This needs about {required} GB free; you have {available} GB.")
ERROR_STORAGE_NEXT = _("Free up some space, then try again.")
ERROR_IMAGE_MISMATCH_NEXT = _("Try again later, or choose a different system.")
ERROR_HELPER_MISSING = _("The Bluefin Media Writer installation is incomplete. Reinstall it and try again.")
ERROR_HELPER_CRASHED = _("The writer stopped unexpectedly.")
ERROR_UNMOUNT = _("The USB stick is in use. Close any files open on it and try again.")
ERROR_DRIVE_GONE = _("The USB stick was removed. Plug it back in and try again.")
ERROR_OPEN_DEVICE = _("Could not open the USB stick for writing.")
CELL_DIGEST_CHANGED = _("The installer image changed since the link was made. Ask for a fresh link and try again.")
CELL_FETCHED = _("Fetched installer image {manifest}.")
TRY_AGAIN = _("Try Again")
CHOOSE_ANOTHER = _("Choose a Different System")
SHOW_DETAILS = _("Show Details")
TECHNICAL_DETAILS = _("Technical Details")
ERROR_PERMISSION = _("Writing to the USB stick needs your permission. Try again and confirm when asked.")
DETAILS_TITLE = _("Details")
COPY = _("Copy")
COPIED = _("Copied")
ABOUT = _("About Bluefin Media Writer")
MAIN_MENU = _("Main Menu")
QUIT_HEADING = _("Quit while working?")
QUIT_BODY = _("If you quit now, you will have to start again, and a USB stick that was being written will not start your computer.")
QUIT_KEEP = _("Keep Working")
QUIT = _("Quit")

# Start page: pick a mode
START_TITLE = _("What would you like to do?")
MODE_MIGRATE = _("Move This Computer to Bluefin")
MODE_MIGRATE_SUBTITLE = _("Switch the system this computer runs. Your files stay.")
# The header bar title of the move pages: short, so it fits at 360 px.
MIGRATE_PAGE_TITLE = _("Move to Bluefin")
MODE_WRITE = _("Write a USB Installer")
MODE_WRITE_SUBTITLE = _("Make a USB stick that installs Bluefin on any computer")
BACK_TO_START = _("Back to the Start")

# Move this computer to Bluefin
MIGRATE_PROBING = _("Checking this computer…")
MIGRATE_UNAVAILABLE_TITLE = _("This computer cannot move to Bluefin from here")
MIGRATE_NOT_BOOTC = _("This computer runs a system that cannot switch to Bluefin directly. Make a USB installer instead.")
MIGRATE_PROBE_PERMISSION = _("Checking this computer needs your permission. Try again and confirm when asked.")
MIGRATE_CHOOSE_TITLE = _("Choose a system")
MIGRATE_CHOOSE_DESCRIPTION = _("This computer switches to the system you pick the next time it restarts.")
# One system in the list (catalog/README.md "Display names"). A TunaOS
# image: "Bluefin GNOME (Fedora base)" over "Based on Fedora 44", with the
# code name in small print. Any other product: "Bluefin" over "GNOME,
# based on Universal Blue (Fedora)".
OFFER_TITLE_TUNAOS = _("Bluefin {desktop}")
# Two TunaOS images with one desktop: the short base tells them apart.
OFFER_TITLE_TUNAOS_DISTINCT = _("Bluefin {desktop} ({base} base)")
OFFER_CODE_NAME = _("Code name: {name}")
OFFER_BASED_ON = _("Based on {base}")
OFFER_PRODUCT_SUBTITLE = _("{desktop}, based on {base}")
MIGRATE_NO_OFFERS = _("No Other Systems Available")
MIGRATE_EXPERIMENTAL = _("Experimental")
MIGRATE_EXPERIMENTAL_DESCRIPTION = _("Nobody has tested these systems from start to finish yet")
MIGRATE_CHECKING = _("Checking {name}…")
MIGRATE_COMPATIBLE = _("Compatible With This Computer")
MIGRATE_INCOMPATIBLE = _("Not Compatible With This Computer")
MIGRATE_INCOMPATIBLE_BODY = _("{name} cannot replace the system on this computer. Choose a different system.")
MIGRATE_UNCHECKED = _("Could Not Check This System")
MIGRATE_UNCHECKED_BODY = _("Check your internet connection, then go back and try again.")
MIGRATE_CHECK_FAILED = _("The check stopped unexpectedly.")
MIGRATE_PLAN_TITLE = _("What Will Happen")
MIGRATE_SUMMARY = (
    _("Your files and settings stay"),
    _("Apps that you installed from Flathub stay"),
    _("{name} downloads now. Then you restart the computer to finish."),
    _("Your current system stays in the boot menu, so you can go back to it"),
)
# The same four lines for a package host (Fedora, Ubuntu, Arch), which
# switches directly and keeps its old system as "Previous system".
MIGRATE_SUMMARY_PACKAGE = (
    _("Your files, accounts and settings stay"),
    _("Apps from Flathub stay. Programs from the package manager of this system do not move over."),
    _("{name} downloads now. Then you restart the computer to finish."),
    _("Your current system stays in the boot menu as “Previous system”, so you can go back to it"),
)
MIGRATE_ROUTE_NOT_READY = _("Moving this computer to that system is not supported yet.")
MIGRATE_CONFIRM_TITLE = _("Confirm the Move")
MIGRATE_CONFIRM_BODY = _("This computer will switch to {name}. Type “{word}” or “migrate” to continue. You will be asked for your password.")
MIGRATE_CONFIRM_ENTRY = _("Type here")
MIGRATE_START = _("Move to {name}")
MIGRATE_RUNNING = _("Moving to {name}")
MIGRATE_RUNNING_HINT = _("Keep this computer on and plugged in. This can take a while.")
# The stages of a running move, in order.
MIGRATE_STAGES = (
    _("Checking this computer"),
    _("Downloading {name}"),
    _("Installing {name}"),
    _("Setting up the boot menu"),
)
MIGRATE_DONE_TITLE = _("Restart to finish")
MIGRATE_DONE_BODY = _("{name} starts the next time this computer restarts.")
MIGRATE_WAY_BACK = _("Your current system stays in the boot menu as the previous entry. Pick it there to go back.")
MIGRATE_WAY_BACK_PACKAGE = _("Your current system stays in the boot menu as “Previous system”. Pick it there to go back.")
MIGRATE_REBOOT = _("Restart Now")
MIGRATE_RESTART_LATER = _("Restart Later")
MIGRATE_REBOOT_FAILED = _("Could not restart. Restart from the system menu.")
MIGRATE_FAILED_TITLE = _("Moving to {name} failed")
MIGRATE_FAILED_FALLBACK = _("The move stopped before it finished.")
MIGRATE_NO_SPACE_TITLE = _("Not enough space")
MIGRATE_NO_SPACE = _("This computer does not have enough free space for {name}. Free up space and try again.")
MIGRATE_NETWORK = _("Could not download {name}. Check your internet connection and try again.")
MIGRATE_PERMISSION = _("Moving this computer needs your permission. Try again and confirm when asked.")
# After a package host switched: the way back to the old system.
MIGRATE_GO_BACK = _("Go Back to {name}")
MIGRATE_GO_BACK_UNNAMED = _("Go Back to the Previous System")
MIGRATE_GO_BACK_SUBTITLE = _("Use the system that this computer had before the move. Your files stay.")
MIGRATE_GO_BACK_CONFIRM_BODY = _("This computer restarts now and starts the previous system from then on. Save your work first. You will be asked for your password.")
MIGRATE_GO_BACK_CONFIRM = _("Restart and Go Back")
MIGRATE_GO_BACK_FAILED = _("Could not go back. When the computer starts, pick “Previous system” in the boot menu.")
MIGRATE_GO_BACK_PERMISSION = _("Going back needs your password. Try again and confirm when asked.")
# ... or remove the old system for good (`bootc-rebase commit`).
MIGRATE_REMOVE_PREVIOUS = _("Remove {name}")
MIGRATE_REMOVE_PREVIOUS_UNNAMED = _("Remove the Previous System")
MIGRATE_REMOVE_SUBTITLE = _("Get back the space that it uses. After this, you cannot go back.")
MIGRATE_REMOVE_CONFIRM_BODY = _("This deletes the previous system permanently. Your files stay. After this, you cannot go back to it. You will be asked for your password.")
MIGRATE_REMOVE_CONFIRM = _("Remove")
MIGRATE_REMOVE_DONE = _("The previous system is removed.")
MIGRATE_REMOVE_FAILED = _("Could not remove the previous system. Nothing changed that you can see.")
MIGRATE_REMOVE_PERMISSION = _("Removing the previous system needs your password. Try again and confirm when asked.")
MIGRATE_OTHER_SYSTEM = _("Choose a Different System")
MIGRATE_QUIT_BODY = _("Quitting now can stop the move part way through.")
