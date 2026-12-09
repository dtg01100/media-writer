// SPDX-License-Identifier: Apache-2.0
// Copyright TunaOS contributors.
//
// Copied from tuna-os/iso-builder desktop/macos/Tests/MediaWriterCoreTests/LaunchLinkTests.swift
// (b7774cf) under the Apache License, Version 2.0 (see LICENSE-APACHE-2.0 at
// the root of this Swift package). Modified in Bootsahi: cell and digest links.
// Distributed as part of Bootsahi (Bluefin Media Writer for macOS, GPL-3.0).

import Foundation
@testable import MediaWriterCore
import XCTest

final class LaunchLinkTests: XCTestCase {
    private func url(_ string: String) -> URL { URL(string: string)! }

    func testValidTargetIDs() throws {
        for id in ["yellowfin:gnome:linux/amd64", "albacore:gnome-hwe:linux/amd64/v2", "flounder-sid:xfce:linux/arm64"] {
            XCTAssertEqual(try LaunchLink.targetID(id), id)
        }
    }

    func testInvalidTargetIDs() {
        for id in ["", "yellowfin", "yellowfin:gnome", "yellowfin:gnome:linux", "Yellowfin:gnome:linux/amd64",
                   "yellowfin:gnome:linux/amd64 ", "yellowfin:gnome:linux/amd64\n", "--fake-helper",
                   "../../etc:passwd:linux/amd64", "a:b:c/d:e"] {
            XCTAssertThrowsError(try LaunchLink.targetID(id), id) {
                XCTAssertEqual($0 as? LaunchLink.Failure, .invalidTargetID, id)
            }
        }
    }

    func testURLEncodedLink() throws {
        XCTAssertEqual(
            try LaunchLink.targetID(from: url("bluefin-media-writer://build?target=yellowfin%3Agnome%3Alinux%2Famd64")),
            "yellowfin:gnome:linux/amd64")
        XCTAssertEqual(
            try LaunchLink.targetID(from: url("bluefin-media-writer://build?target=albacore%3Agnome-hwe%3Alinux%2Famd64%2Fv2")),
            "albacore:gnome-hwe:linux/amd64/v2")
    }

    func testUnencodedTrailingSlashAndCase() throws {
        for link in ["bluefin-media-writer://build?target=yellowfin:gnome:linux/amd64",
                     "bluefin-media-writer://build/?target=yellowfin%3Agnome%3Alinux%2Famd64",
                     "BLUEFIN-MEDIA-WRITER://BUILD?target=yellowfin%3Agnome%3Alinux%2Famd64"] {
            XCTAssertEqual(try LaunchLink.targetID(from: url(link)), "yellowfin:gnome:linux/amd64", link)
        }
    }

    func testRefusedLinks() {
        let cases: [(String, LaunchLink.Failure)] = [
            ("https://projectbluefin.io/?target=yellowfin%3Agnome%3Alinux%2Famd64", .notALink),
            ("file:///Users/u/build-request.json", .notALink),
            ("bluefin-media-writer://write?target=yellowfin%3Agnome%3Alinux%2Famd64", .unknownAction),
            ("bluefin-media-writer://build/extra?target=yellowfin%3Agnome%3Alinux%2Famd64", .unknownAction),
            ("bluefin-media-writer://build", .missingTarget),
            ("bluefin-media-writer://build?target=", .missingTarget),
            ("bluefin-media-writer://build?target=a%3Ab%3Alinux%2Famd64&target=c%3Ad%3Alinux%2Famd64", .missingTarget),
            ("bluefin-media-writer://build?target=not-a-target", .invalidTargetID),
            ("bluefin-media-writer://build?target=yellowfin%3Agnome%3Alinux%2Famd64%0A", .invalidTargetID),
        ]
        for (link, expected) in cases {
            XCTAssertThrowsError(try LaunchLink.targetID(from: url(link)), link) {
                XCTAssertEqual($0 as? LaunchLink.Failure, expected, link)
            }
        }
    }

    // MARK: Cell links (…&cell=REF&digest=sha256:…)

    private let digest = "sha256:" + String(repeating: "0123456789abcdef", count: 4)

    func testCellAndDigestAreParsed() throws {
        let link = try LaunchLink.parse(url(
            "bluefin-media-writer://build?target=bonito%3Agnome%3Alinux%2Famd64"
                + "&cell=ghcr.io%2Ftuna-os%2Finstaller-medium%3Abonito-gnome&digest=\(digest)"))
        XCTAssertEqual(link, LaunchLink.Link(
            target: "bonito:gnome:linux/amd64", cell: "ghcr.io/tuna-os/installer-medium:bonito-gnome", digest: digest))
    }

    func testCellWithoutDigestAndPlainLink() throws {
        XCTAssertEqual(
            try LaunchLink.parse(url("bluefin-media-writer://build?target=bonito%3Agnome%3Alinux%2Famd64&cell=ghcr.io%2Fx%3Ay")),
            LaunchLink.Link(target: "bonito:gnome:linux/amd64", cell: "ghcr.io/x:y"))
        XCTAssertEqual(
            try LaunchLink.parse(url("bluefin-media-writer://build?target=bonito%3Agnome%3Alinux%2Famd64")),
            LaunchLink.Link(target: "bonito:gnome:linux/amd64"))
    }

    /// PROTOCOL.md's refusals for cell links, plus a cell that is not a
    /// single registry reference. A refused link selects nothing.
    func testRefusedCellLinks() {
        let base = "bluefin-media-writer://build?target=bonito%3Agnome%3Alinux%2Famd64"
        let cases: [(String, LaunchLink.Failure)] = [
            (base + "&cell=a&cell=b", .invalidCell),
            (base + "&cell=a&digest=\(digest)&digest=\(digest)", .invalidCell),
            (base + "&digest=\(digest)", .digestWithoutCell),
            (base + "&cell=a&digest=sha256:abc", .invalidDigest),
            (base + "&cell=a&digest=md5:" + String(repeating: "0", count: 64), .invalidDigest),
            (base + "&cell=a&digest=sha256:" + String(repeating: "g", count: 64), .invalidDigest),
            (base + "&cell=a%20b", .invalidCell),
            (base + "&cell=a%3Fb", .invalidCell),
            (base + "&cell=%2Ftmp%2Ffake-cell", .invalidCell),
            (base + "&cell=--force-overwrite", .invalidCell),
            (base + "&cell=..%2Finstaller%3Alatest", .invalidCell),
            (base + "&cell=ghcr.io%2Ftuna-os%2Fexample-installer", .invalidCell),
            ("bluefin-media-writer://build?cell=a", .missingTarget),
        ]
        for (link, expected) in cases {
            XCTAssertThrowsError(try LaunchLink.parse(url(link)), link) {
                XCTAssertEqual($0 as? LaunchLink.Failure, expected, link)
            }
        }
    }

    func testACellMustBeARegistryReference() {
        for cell in ["ghcr.io/tuna-os/installer-medium:bonito-gnome",
                     "ghcr.io/tuna-os/installer-medium@sha256:" + String(repeating: "ab", count: 32),
                     "registry.example.net:5000/someone/else:stable",
                     "ghcr.io/x:y"] {
            XCTAssertTrue(LaunchLink.isCellRef(cell), cell)
        }
        for cell in ["", "a", "/tmp/fake-cell", "--force-overwrite", "../installer:latest",
                     "ghcr.io/tuna-os/example-installer", "GHCR.IO/tuna-os/x:y",
                     "ghcr.io/tuna-os/x:y z"] {
            XCTAssertFalse(LaunchLink.isCellRef(cell), cell)
        }
    }

    func testACellMustSitUnderTheTargetsImageNamespace() {
        let image = "ghcr.io/tuna-os/yellowfin:gnome"
        XCTAssertTrue(LaunchLink.cellInNamespace("ghcr.io/tuna-os/installer:stable", image: image))
        XCTAssertFalse(LaunchLink.cellInNamespace("ghcr.io/someone/else:stable", image: image))
        XCTAssertFalse(LaunchLink.cellInNamespace("registry.example.net/tuna-os/else:stable", image: image))
        XCTAssertFalse(LaunchLink.cellInNamespace("ghcr.io/tuna-os-evil/else:stable", image: image))
        XCTAssertFalse(LaunchLink.cellInNamespace("ghcr.io/tuna-os/else:stable", image: nil))
        XCTAssertFalse(LaunchLink.cellInNamespace("ghcr.io/tuna-os/else:stable", image: "yellowfin:gnome"))
    }
}
