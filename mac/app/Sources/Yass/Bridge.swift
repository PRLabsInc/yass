import Foundation

struct BridgeError: LocalizedError {
    let message: String
    var status = 0
    var errorDescription: String? { message }
}

private struct ErrorBody: Decodable { let error: String }

final class Bridge {
    let base: URL
    private let token: String
    private let process: Process
    private let input: Pipe
    private let decoder: JSONDecoder

    private init(base: URL, token: String, process: Process, input: Pipe) {
        self.base = base
        self.token = token
        self.process = process
        self.input = input
        let d = JSONDecoder()
        d.keyDecodingStrategy = .convertFromSnakeCase
        self.decoder = d
    }

    static func launch() throws -> Bridge {
        let env = ProcessInfo.processInfo.environment
        let helper: URL
        if let override = env["YASS_BRIDGE"] {
            helper = URL(fileURLWithPath: override)
        } else if let bundled = Bundle.main.url(forAuxiliaryExecutable: "yass-bridge") {
            helper = bundled
        } else {
            throw BridgeError(message: "The yass helper is missing from the app.")
        }
        let p = Process()
        p.executableURL = helper
        if let cfg = env["YASS_CONFIG"] { p.arguments = ["-config", cfg] }
        let stdin = Pipe()
        let stdout = Pipe()
        p.standardInput = stdin
        p.standardOutput = stdout
        try p.run()
        var buf = Data()
        while !buf.contains(0x0a) {
            let chunk = stdout.fileHandleForReading.availableData
            if chunk.isEmpty { break }
            buf.append(chunk)
        }
        struct Hello: Decodable { let port: Int; let token: String }
        guard let hello = try? JSONDecoder().decode(Hello.self, from: buf),
              let url = URL(string: "http://127.0.0.1:\(hello.port)") else {
            p.terminate()
            throw BridgeError(message: "The yass helper did not start.")
        }
        return Bridge(base: url, token: hello.token, process: p, input: stdin)
    }

    func stop() {
        try? input.fileHandleForWriting.close()
        process.terminate()
    }

    private func make(_ method: String, _ path: String, body: [String: Any]? = nil) -> URLRequest {
        var r = URLRequest(url: URL(string: base.absoluteString + path)!)
        r.httpMethod = method
        r.setValue("Bearer " + token, forHTTPHeaderField: "Authorization")
        r.timeoutInterval = 900
        if let body {
            r.httpBody = try? JSONSerialization.data(withJSONObject: body)
            r.setValue("application/json", forHTTPHeaderField: "Content-Type")
        }
        return r
    }

    func send<T: Decodable>(_ method: String, _ path: String, body: [String: Any]? = nil) async throws -> T {
        let (data, resp) = try await URLSession.shared.data(for: make(method, path, body: body))
        let code = (resp as? HTTPURLResponse)?.statusCode ?? 0
        if code >= 400 {
            let msg = (try? JSONDecoder().decode(ErrorBody.self, from: data).error) ?? "The server answered \(code)."
            throw BridgeError(message: msg, status: code)
        }
        if T.self == Empty.self { return Empty() as! T }
        return try decoder.decode(T.self, from: data)
    }

    func decode<T: Decodable>(_ type: T.Type, _ text: String) -> T? {
        try? decoder.decode(type, from: Data(text.utf8))
    }

    func stream(server: String) -> AsyncThrowingStream<(String, String), Error> {
        let req = make("GET", "/s/\(server)/bridge/stream")
        return AsyncThrowingStream { continuation in
            let task = Task {
                do {
                    let cfg = URLSessionConfiguration.ephemeral
                    cfg.timeoutIntervalForRequest = 60
                    cfg.timeoutIntervalForResource = 60 * 60 * 24 * 30
                    let (bytes, _) = try await URLSession(configuration: cfg).bytes(for: req)
                    var event = ""
                    for try await line in bytes.lines {
                        if line.hasPrefix("event:") {
                            event = line.dropFirst(6).trimmingCharacters(in: .whitespaces)
                        } else if line.hasPrefix("data:") {
                            continuation.yield((event, line.dropFirst(5).trimmingCharacters(in: .whitespaces)))
                        }
                    }
                    continuation.finish()
                } catch {
                    continuation.finish(throwing: error)
                }
            }
            continuation.onTermination = { _ in task.cancel() }
        }
    }
}
