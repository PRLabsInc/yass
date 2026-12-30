/** Zero-dependency TypeScript SDK for yassd (/v1 API). */

export interface Sandbox {
  id: string;
  name: string;
  runtime: string;
  image: string;
  status: string;
  vcpus: number;
  memory_mb: number;
  network_policy?: "allow" | "deny";
  browser?: boolean;
  browser_ready?: boolean;
  created_at: string;
}

export interface PoolStatus {
  browser: {
    size: number;
    ready: number;
    snapshot: boolean;
    sandboxes: { id: string; status: "starting" | "ready" | "outdated"; memory_mb?: number; created_at: string }[];
  };
}

export interface ExecResult {
  exit_code: number;
  stdout: string;
  stderr: string;
  duration_ms: number;
}

export interface PlaybackFile {
  path: string;
  status: "added" | "modified" | "deleted";
  added: number;
  removed: number;
  last_step?: number;
  last_checkpoint?: string;
}

export interface PlaybackCheckpoint {
  id: string;
  step: number;
  kind: "step" | "outside" | "during";
  at: string;
  files: PlaybackFile[];
  files_omitted?: number;
  concurrent_steps?: number[];
}

export interface PlaybackStep {
  seq: number;
  started_at: string;
  duration_ms: number;
  command: string;
  exit_code: number;
  status: "ok" | "failed" | "error" | "cut" | "running";
  stdout: string;
  stderr: string;
  truncated: boolean;
  error?: string;
  checkpoints: PlaybackCheckpoint[];
}

export interface Playback {
  sandbox_id: string;
  name: string;
  recording: boolean;
  file_states: boolean;
  file_states_reason?: string;
  baseline?: string;
  summary: {
    steps: number;
    failed_steps: number;
    checkpoints: number;
    files_changed: number;
    first_at?: string;
    last_at?: string;
    not_recorded: string[];
  };
  files: PlaybackFile[];
  files_omitted?: number;
  steps?: PlaybackStep[];
  not_run?: PlaybackProposal[];
  forks?: PlaybackFork[];
  forked_from?: PlaybackFork;
  next_from?: number;
}

export interface PlaybackProposal {
  id: string;
  at: string;
  after_step: number;
  tool?: string;
  command: string;
  source?: string;
  status: "not_run" | "blocked";
  reason?: string;
}

export interface PlaybackFork {
  sandbox_id: string;
  name: string;
  checkpoint: string;
  step: number;
  at: string;
}

export interface PlaybackForkResult {
  sandbox: Sandbox;
  source: string;
  checkpoint: string;
  step: number;
  restored: string;
  not_changed: string;
}

export interface PlaybackDiff {
  checkpoint: string;
  parent: string;
  step: number;
  kind: "step" | "outside" | "during" | "baseline";
  diff: string;
  truncated: boolean;
}

export interface PlaybackBlame {
  path: string;
  checkpoint: string;
  lines: { line: number; text: string; checkpoint: string; step: number; kind: "step" | "outside" | "during" | "baseline" }[];
  truncated: boolean;
}

export interface PlaybackExport {
  format: "yass-playback";
  version: number;
  yass_version: string;
  exported_at: string;
  notice: string;
  playback: Playback;
  diffs: PlaybackDiff[];
  blames: PlaybackBlame[];
  left_out: string[];
  redacted: number;
}

export class YassClient {
  private readonly baseUrl: string;
  private readonly token: string;

  constructor(opts: { baseUrl?: string; token?: string } = {}) {
    this.baseUrl = (opts.baseUrl ?? process.env.YASS_API_BASE ?? "http://127.0.0.1:7742").replace(/\/$/, "");
    this.token = opts.token ?? process.env.YASS_TOKEN ?? "";
  }

  private async request<T>(method: string, path: string, body?: unknown): Promise<T> {
    const headers: Record<string, string> = { Accept: "application/json" };
    if (body !== undefined) headers["Content-Type"] = "application/json";
    if (this.token) headers["Authorization"] = `Bearer ${this.token}`;

    const res = await fetch(`${this.baseUrl}${path}`, {
      method,
      headers,
      body: body !== undefined ? JSON.stringify(body) : undefined,
    });
    const text = await res.text();
    if (!res.ok) throw new Error(`yass (${res.status}): ${text}`);
    return (text ? JSON.parse(text) : {}) as T;
  }

  private async files(method: string, sandbox: string, path: string, archive?: Uint8Array): Promise<Response> {
    const headers: Record<string, string> = {};
    if (archive !== undefined) headers["Content-Type"] = "application/gzip";
    if (this.token) headers["Authorization"] = `Bearer ${this.token}`;
    const url = `${this.baseUrl}/v1/sandboxes/${encodeURIComponent(sandbox)}/files?path=${encodeURIComponent(path)}`;
    const res = await fetch(url, { method, headers, body: archive as RequestInit["body"] });
    if (!res.ok) throw new Error(`yass (${res.status}): ${await res.text()}`);
    return res;
  }

  async copyIn(sandbox: string, dir: string, archive: Uint8Array): Promise<{ path: string; bytes: number }> {
    return (await (await this.files("PUT", sandbox, dir, archive)).json()) as { path: string; bytes: number };
  }

  async copyOut(sandbox: string, path: string): Promise<Uint8Array> {
    return new Uint8Array(await (await this.files("GET", sandbox, path)).arrayBuffer());
  }

  health() {
    return this.request<Record<string, unknown>>("GET", "/v1/health");
  }

  async listSandboxes(): Promise<Sandbox[]> {
    const r = await this.request<{ sandboxes: Sandbox[] }>("GET", "/v1/sandboxes");
    return r.sandboxes ?? [];
  }

  createSandbox(opts: {
    name?: string;
    image?: string;
    from?: string;
    vcpus?: number;
    memory_mb?: number;
    network_policy?: "allow" | "deny";
    browser?: boolean;
    idle_timeout_sec?: number;
  } = {}) {
    return this.request<Sandbox>("POST", "/v1/sandboxes", opts);
  }

  exec(sandbox: string, command: string, opts: { work_dir?: string; timeout_seconds?: number } = {}) {
    return this.request<ExecResult>("POST", `/v1/sandboxes/${encodeURIComponent(sandbox)}/exec`, { command, ...opts });
  }

  fork(source: string, name?: string) {
    return this.request<Sandbox>("POST", `/v1/sandboxes/${encodeURIComponent(source)}/fork`, { name });
  }

  snapshot(sandbox: string, name: string) {
    return this.request("POST", `/v1/sandboxes/${encodeURIComponent(sandbox)}/snapshots`, { name });
  }

  stop(sandbox: string) {
    return this.request<Sandbox>("POST", `/v1/sandboxes/${encodeURIComponent(sandbox)}/stop`);
  }

  pause(sandbox: string) {
    return this.request<Sandbox>("POST", `/v1/sandboxes/${encodeURIComponent(sandbox)}/pause`);
  }

  resume(sandbox: string) {
    return this.request<Sandbox>("POST", `/v1/sandboxes/${encodeURIComponent(sandbox)}/resume`);
  }

  verify(sandbox: string, opts: { port?: number; path?: string; require_browser?: boolean; include_screenshot?: boolean } = {}) {
    return this.request<{ mode: "browser" | "http"; status: number; console_errors: string[]; screenshot_base64?: string; error?: string }>(
      "POST",
      `/v1/sandboxes/${encodeURIComponent(sandbox)}/verify`,
      opts,
    );
  }

  screenshot(sandbox: string) {
    return this.request<{ png: string; width: number; height: number }>("GET", `/v1/sandboxes/${encodeURIComponent(sandbox)}/computer/screenshot`);
  }

  click(sandbox: string, x: number, y: number, button: "left" | "middle" | "right" | "double" = "left") {
    return this.request<{ ok: boolean }>("POST", `/v1/sandboxes/${encodeURIComponent(sandbox)}/computer/click`, { x, y, button });
  }

  type(sandbox: string, text: string) {
    return this.request<{ ok: boolean }>("POST", `/v1/sandboxes/${encodeURIComponent(sandbox)}/computer/type`, { text });
  }

  key(sandbox: string, combo: string) {
    return this.request<{ ok: boolean }>("POST", `/v1/sandboxes/${encodeURIComponent(sandbox)}/computer/key`, { combo });
  }

  scroll(sandbox: string, x: number, y: number, dx = 0, dy = 0) {
    return this.request<{ ok: boolean }>("POST", `/v1/sandboxes/${encodeURIComponent(sandbox)}/computer/scroll`, { x, y, dx, dy });
  }

  cursor(sandbox: string) {
    return this.request<{ x: number; y: number }>("GET", `/v1/sandboxes/${encodeURIComponent(sandbox)}/computer/cursor`);
  }

  browser(sandbox: string, tool: string, args: Record<string, unknown> = {}) {
    return this.request<{ text: string; is_error: boolean; truncated?: boolean }>("POST", `/v1/sandboxes/${encodeURIComponent(sandbox)}/browser/tools/${encodeURIComponent(tool)}`, args);
  }

  pool() {
    return this.request<PoolStatus>("GET", "/v1/pool?memory=1");
  }

  poolSet(opts: { browser: number }) {
    return this.request<PoolStatus>("PUT", "/v1/pool", opts);
  }

  playback(sandbox: string, opts: { steps?: boolean; output?: boolean; from?: number; limit?: number } = {}) {
    const query = new URLSearchParams();
    if (opts.steps === false) query.set("steps", "false");
    if (opts.output === false) query.set("output", "false");
    if (opts.from) query.set("from", String(opts.from));
    if (opts.limit) query.set("limit", String(opts.limit));
    const suffix = query.toString() ? `?${query}` : "";
    return this.request<Playback>("GET", `/v1/sandboxes/${encodeURIComponent(sandbox)}/playback${suffix}`);
  }

  playbackDiff(sandbox: string, checkpoint: string) {
    const query = new URLSearchParams({ checkpoint });
    return this.request<PlaybackDiff>("GET", `/v1/sandboxes/${encodeURIComponent(sandbox)}/playback/diff?${query}`);
  }

  playbackBlame(sandbox: string, path: string, checkpoint?: string) {
    const query = new URLSearchParams({ path });
    if (checkpoint) query.set("checkpoint", checkpoint);
    return this.request<PlaybackBlame>("GET", `/v1/sandboxes/${encodeURIComponent(sandbox)}/playback/blame?${query}`);
  }

  playbackFork(sandbox: string, step: number, name?: string) {
    return this.request<PlaybackForkResult>("POST", `/v1/sandboxes/${encodeURIComponent(sandbox)}/playback/fork`, { step, name });
  }

  playbackExport(sandbox: string, opts: { content?: boolean } = {}) {
    const suffix = opts.content === false ? "?content=false" : "";
    return this.request<PlaybackExport>("GET", `/v1/sandboxes/${encodeURIComponent(sandbox)}/playback/export${suffix}`);
  }

  delete(sandbox: string) {
    return this.request<{ deleted: string }>("DELETE", `/v1/sandboxes/${encodeURIComponent(sandbox)}`);
  }
}
