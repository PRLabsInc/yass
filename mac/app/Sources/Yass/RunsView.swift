import SwiftUI

struct RunsView: View {
    @Environment(AppModel.self) private var model
    @State private var prompt = ""
    @State private var agent = "claude"
    @Environment(\.colorScheme) private var scheme
    @State private var browser = false

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            PageHeader(title: "Runs", subtitle: "Give an agent a task. It works in its own sandbox.") { EmptyView() }
            TextEditor(text: $prompt)
                .font(.system(size: 14)).scrollContentBackground(.hidden)
                .frame(height: 76).padding(10)
                .overlay(RoundedRectangle(cornerRadius: 10).strokeBorder(Theme.line, lineWidth: 1))
                .overlay(alignment: .topLeading) {
                    if prompt.isEmpty {
                        Text(agent == "shell" ? "A command to run" : "What should the agent do?")
                            .font(.system(size: 14)).foregroundStyle(Theme.text3).padding(.horizontal, 15).padding(.vertical, 10).allowsHitTesting(false)
                    }
                }
            HStack(spacing: 14) {
                HStack(spacing: 0) {
                    ForEach(["claude", "codex", "shell"], id: \.self) { a in
                        Button { agent = a } label: {
                            HStack(spacing: 7) {
                                if let image = agentLogo(a) {
                                    Image(nsImage: image).resizable().interpolation(.high).frame(width: 15, height: 15)
                                }
                                Text(agentName(a)).font(.system(size: 13))
                                    .foregroundStyle(agent == a ? Theme.text : Theme.text2)
                            }
                            .padding(.horizontal, 12).frame(height: 28)
                            .background(RoundedRectangle(cornerRadius: 6).fill(agent == a ? Theme.tint : .clear))
                            .contentShape(Rectangle())
                        }
                        .buttonStyle(.plain)
                    }
                }
                .padding(2)
                .background(RoundedRectangle(cornerRadius: 8).strokeBorder(Theme.line, lineWidth: 1))
                HStack(spacing: 8) {
                    Switch(on: browser) { browser.toggle() }
                    Text("Give it a browser").font(.system(size: 13)).foregroundStyle(Theme.text2)
                }
                .padding(.leading, 4)
                Spacer()
                Button("Run") {
                    let p = prompt
                    prompt = ""
                    Task { await model.run(prompt: p, agent: agent, browser: browser) }
                }
                .buttonStyle(PrimaryPill())
                .disabled(prompt.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty || !model.connected)
            }
            .padding(.top, 12).padding(.bottom, 18)
            Hairline()
            ScrollView {
                LazyVStack(alignment: .leading, spacing: 0) {
                    if model.runs.isEmpty {
                        Text("Runs you start here show up below with their output.")
                            .font(.system(size: 13)).foregroundStyle(Theme.text2).padding(.top, 18)
                    }
                    ForEach(model.runs) { r in
                        RunRow(run: r)
                        Hairline()
                    }
                }
            }
        }
    }

    private func agentName(_ a: String) -> String {
        switch a {
        case "claude": return "Claude Code"
        case "codex": return "Codex"
        default: return "Shell command"
        }
    }

    private func agentLogo(_ a: String) -> NSImage? {
        let file: String
        switch a {
        case "claude": file = "anthropic"
        case "codex": file = "openai"
        default: return nil
        }
        let base = Bundle.main.resourceURL?.appendingPathComponent("ai")
        if scheme == .dark, let dark = base?.appendingPathComponent(file + "-dark.png"), let image = NSImage(contentsOf: dark) { return image }
        return base.flatMap { NSImage(contentsOf: $0.appendingPathComponent(file + ".png")) }
    }
}

struct RunRow: View {
    @Environment(AppModel.self) private var model
    let run: Run

    private var label: String {
        switch run.status {
        case "done": return String(format: "done in %.1fs", run.elapsedSec)
        case "failed": return run.error == nil ? String(format: "exit %d after %.1fs", run.exitCode, run.elapsedSec) : "failed"
        default: return run.status
        }
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            HStack(spacing: 10) {
                Dot(status: run.status)
                Text(run.prompt).font(.system(size: 14, weight: .medium)).lineLimit(1)
                Spacer()
                Text(run.agent).font(Theme.mono(12)).foregroundStyle(Theme.text3)
                Text(label).font(Theme.mono(12)).foregroundStyle(Theme.text2)
            }
            if let sb = run.sandbox {
                Button {
                    if let s = model.sandbox(named: sb) { model.section = .sandboxes; model.open(s) }
                } label: {
                    Text(sb).font(Theme.mono(12)).foregroundStyle(Theme.accent)
                }
                .buttonStyle(.plain)
            }
            if let e = run.error { Text(e).font(Theme.mono(12)).foregroundStyle(Theme.bad).textSelection(.enabled) }
            if let out = run.stdout, !out.isEmpty {
                Text(out.trimmingCharacters(in: .newlines)).font(Theme.mono(12)).foregroundStyle(Theme.text).textSelection(.enabled)
            }
            if let err = run.stderr, !err.isEmpty {
                Text(err.trimmingCharacters(in: .newlines)).font(Theme.mono(12)).foregroundStyle(Theme.text2).textSelection(.enabled)
            }
        }
        .padding(.vertical, 14)
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}
