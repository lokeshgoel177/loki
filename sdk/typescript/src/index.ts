export interface LokiClientOptions {
  baseUrl?: string;
  token?: string;
}

export interface SessionRunRequest {
  assistantId?: string;
  prompt: string;
  runtime?: "native" | "langgraph" | "a2a";
}

export interface LokiStreamEvent {
  event: string;
  data: Record<string, unknown>;
}

/**
 * Lightweight zero-dependency TypeScript client for agentd HTTP / Agent Protocol endpoints.
 */
export class LokiClient {
  private readonly baseUrl: string;
  private readonly token?: string;

  constructor(opts: LokiClientOptions = {}) {
    this.baseUrl = (opts.baseUrl ?? "http://127.0.0.1:7432").replace(/\/+$/, "");
    this.token = opts.token;
  }

  private headers(): Record<string, string> {
    const h: Record<string, string> = { "Content-Type": "application/json" };
    if (this.token) {
      h["Authorization"] = `Bearer ${this.token}`;
    }
    return h;
  }

  async createSession(workingDir: string): Promise<{ session_id: string }> {
    const res = await fetch(`${this.baseUrl}/threads`, {
      method: "POST",
      headers: this.headers(),
      body: JSON.stringify({ metadata: { working_dir: workingDir } }),
    });
    if (!res.ok) throw new Error(`createSession failed: ${res.status}`);
    const body = (await res.json()) as { thread_id: string };
    return { session_id: body.thread_id };
  }

  async *streamPrompt(sessionId: string, req: SessionRunRequest): AsyncGenerator<LokiStreamEvent> {
    const res = await fetch(`${this.baseUrl}/threads/${encodeURIComponent(sessionId)}/runs/stream`, {
      method: "POST",
      headers: this.headers(),
      body: JSON.stringify({
        assistant_id: req.assistantId ?? req.runtime ?? "native",
        input: { prompt: req.prompt },
      }),
    });
    if (!res.ok || !res.body) throw new Error(`streamPrompt failed: ${res.status}`);

    const reader = res.body.getReader();
    const decoder = new TextDecoder();
    let buf = "";
    let currentEvent = "message";

    while (true) {
      const { value, done } = await reader.read();
      if (done) break;
      buf += decoder.decode(value, { stream: true });
      const lines = buf.split("\n");
      buf = lines.pop() ?? "";
      for (const raw of lines) {
        const line = raw.trimEnd();
        if (line.startsWith("event:")) {
          currentEvent = line.slice(6).trim();
        } else if (line.startsWith("data:")) {
          const payload = line.slice(5).trim();
          if (payload === "[DONE]") return;
          try {
            yield { event: currentEvent, data: JSON.parse(payload) as Record<string, unknown> };
          } catch {
            yield { event: currentEvent, data: { raw: payload } };
          }
        }
      }
    }
  }
}

export async function createAgentSession(workingDir: string, opts?: LokiClientOptions) {
  const client = new LokiClient(opts);
  const { session_id } = await client.createSession(workingDir);
  return {
    sessionId: session_id,
    prompt: (prompt: string) => client.streamPrompt(session_id, { prompt }),
  };
}
