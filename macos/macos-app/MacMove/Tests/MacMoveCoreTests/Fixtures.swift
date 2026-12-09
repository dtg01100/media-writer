import Foundation
import XCTest
@testable import MacMoveCore

/// Reads the files under Tests/MacMoveCoreTests/Fixtures.
enum Fixtures {
    static func url(_ path: String) throws -> URL {
        let base = try XCTUnwrap(Bundle.module.resourceURL).appendingPathComponent("Fixtures")
        let url = base.appendingPathComponent(path)
        guard FileManager.default.fileExists(atPath: url.path) else {
            throw NSError(domain: "Fixtures", code: 1, userInfo: [NSLocalizedDescriptionKey: "missing fixture \(path)"])
        }
        return url
    }

    static func data(_ path: String) throws -> Data {
        try Data(contentsOf: url(path))
    }

    static func text(_ path: String) throws -> String {
        String(decoding: try data(path), as: UTF8.self)
    }

    static func profile(_ name: String) throws -> MacProfile {
        try MacProfile.decode(data("profiles/\(name).json"))
    }

    /// Every profile fixture name, without ".json".
    static func profileNames() throws -> [String] {
        let directory = try url("profiles")
        return try FileManager.default.contentsOfDirectory(atPath: directory.path)
            .filter { $0.hasSuffix(".json") }
            .map { String($0.dropLast(5)) }
            .sorted()
    }
}
