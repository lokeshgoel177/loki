import * as cp from 'child_process';
import * as fs from 'fs';
import * as net from 'net';
import * as os from 'os';
import * as path from 'path';
import { EventEmitter } from 'events';

export interface MessageEnvelope {
  jsonrpc: string;
  id?: string;
  method?: string;
  params?: unknown;
  result?: unknown;
  error?: { code: number; message: string };
  seq_id?: number;
  session_id?: string;
}

export function defaultSocketPath(): string {
  if (process.env.LOKI_SOCKET_PATH) {
    return process.env.LOKI_SOCKET_PATH;
  }
  if (process.platform === 'win32') {
    const user = os.userInfo().username || process.env.USERNAME || 'default';
    return `\\\\.\\pipe\\loki-agentd-${user}`;
  }
  if (process.env.XDG_RUNTIME_DIR) {
    return path.join(process.env.XDG_RUNTIME_DIR, 'loki', 'agentd.sock');
  }
  return path.join(os.homedir(), '.loki', 'agentd.sock');
}

export function resolveSocketPath(daemonBinDir?: string): string {
  const exeName = process.platform === 'win32' ? 'loki.exe' : 'loki';
  const candidates: string[] = [];
  if (daemonBinDir) {
    const candidate = path.join(daemonBinDir, exeName);
    if (fs.existsSync(candidate)) {
      candidates.push(candidate);
    }
  }
  candidates.push(exeName);

  for (const cmd of candidates) {
    try {
      const out = cp.execFileSync(cmd, ['socket-path'], {
        encoding: 'utf8',
        timeout: 2000,
        windowsHide: true,
      }).trim();
      if (out) {
        return out;
      }
    } catch {
      // Fall back to next candidate or platform default.
    }
  }
  return defaultSocketPath();
}

export class IpcClient extends EventEmitter {
  private socket: net.Socket | null = null;
  private buffer: Buffer = Buffer.alloc(0);
  private nextId = 0;
  private pending = new Map<string, { resolve: (v: unknown) => void; reject: (e: Error) => void; timer?: NodeJS.Timeout }>();
  private readonly socketPath: string;
  private disposed = false;
  private connectingPromise: Promise<void> | null = null;
  private reconnectTimer: NodeJS.Timeout | null = null;
  private pingTimer: NodeJS.Timeout | null = null;
  private reconnectAttempt = 0;

  constructor(
    socketPath?: string,
    private readonly daemonBinDir?: string
  ) {
    super();
    this.socketPath = socketPath ?? resolveSocketPath(daemonBinDir);
  }

  public isConnected(): boolean {
    return this.socket !== null;
  }

  public async connect(): Promise<void> {
    if (this.disposed) {
      throw new Error('IpcClient is disposed');
    }
    if (this.socket) {
      return;
    }
    if (this.connectingPromise) {
      return this.connectingPromise;
    }
    this.connectingPromise = this.connectInternal().finally(() => {
      this.connectingPromise = null;
    });
    return this.connectingPromise;
  }

  private async connectInternal(): Promise<void> {
    try {
      await this.dialOnce();
    } catch (err) {
      const code = (err as NodeJS.ErrnoException)?.code;
      if (code === 'ENOENT' || code === 'ECONNREFUSED') {
        this.spawnDaemon();
        for (let i = 0; i < 15; i++) {
          await new Promise((r) => setTimeout(r, 200));
          try {
            await this.dialOnce();
            return;
          } catch {
            // keep polling until daemon binds IPC pipe
          }
        }
      }
      throw err;
    }
  }

  private spawnDaemon(): void {
    const exeName = process.platform === 'win32' ? 'agentd.exe' : 'agentd';
    let cmd = exeName;
    if (this.daemonBinDir) {
      const candidate = path.join(this.daemonBinDir, exeName);
      if (fs.existsSync(candidate)) {
        cmd = candidate;
      }
    }
    const child = cp.spawn(cmd, [], {
      detached: true,
      stdio: 'ignore',
      windowsHide: true,
    });
    child.unref();
  }

  private dialOnce(): Promise<void> {
    if (this.socket) {
      return Promise.resolve();
    }
    return new Promise((resolve, reject) => {
      const sock = net.createConnection(this.socketPath);
      sock.once('connect', () => {
        this.socket = sock;
        this.reconnectAttempt = 0;
        if (this.reconnectTimer) {
          clearTimeout(this.reconnectTimer);
          this.reconnectTimer = null;
        }
        this.startHeartbeat();
        this.emit('connected');
        resolve();
      });
      sock.once('error', (err) => {
        if (!this.socket) {
          reject(err);
        }
      });
      sock.on('data', (chunk: Buffer) => this.onData(chunk));
      sock.on('close', () => {
        this.socket = null;
        this.stopHeartbeat();
        for (const [, p] of this.pending) {
          if (p.timer) {
            clearTimeout(p.timer);
          }
          p.reject(new Error('IPC connection closed'));
        }
        this.pending.clear();
        this.emit('disconnected');
        if (!this.disposed) {
          this.scheduleReconnect();
        }
      });
    });
  }

  private startHeartbeat(): void {
    this.stopHeartbeat();
    this.pingTimer = setInterval(() => {
      if (!this.socket || this.disposed) {
        return;
      }
      this.call('ping', undefined, 3000).catch(() => {
        this.socket?.destroy();
      });
    }, 15000);
    this.pingTimer.unref();
  }

  private stopHeartbeat(): void {
    if (this.pingTimer) {
      clearInterval(this.pingTimer);
      this.pingTimer = null;
    }
  }

  private scheduleReconnect(): void {
    if (this.reconnectTimer || this.disposed) {
      return;
    }
    const delayMs = Math.min(500 * Math.pow(2, this.reconnectAttempt), 15000);
    this.reconnectAttempt++;
    this.emit('reconnecting', { attempt: this.reconnectAttempt, delayMs });
    this.reconnectTimer = setTimeout(() => {
      this.reconnectTimer = null;
      if (this.disposed || this.socket) {
        return;
      }
      this.dialOnce().catch(() => {
        if (!this.disposed) {
          this.scheduleReconnect();
        }
      });
    }, delayMs);
    this.reconnectTimer.unref();
  }

  public call<T = unknown>(method: string, params?: unknown, timeoutMs = 15000): Promise<T> {
    if (!this.socket) {
      return Promise.reject(new Error('Not connected to agentd'));
    }
    const id = `vscode-${++this.nextId}`;
    const env: MessageEnvelope = {
      jsonrpc: '2.0',
      id,
      method,
      params,
    };
    const body = Buffer.from(JSON.stringify(env), 'utf8');
    const header = Buffer.alloc(4);
    header.writeUInt32BE(body.length, 0);

    return new Promise<T>((resolve, reject) => {
      const timer = timeoutMs > 0
        ? setTimeout(() => {
            if (this.pending.delete(id)) {
              reject(new Error(`RPC timeout after ${timeoutMs}ms: ${method}`));
            }
          }, timeoutMs)
        : undefined;

      this.pending.set(id, {
        resolve: resolve as (v: unknown) => void,
        reject,
        timer,
      });
      this.socket!.write(Buffer.concat([header, body]));
    });
  }

  public dispose(): void {
    this.disposed = true;
    this.stopHeartbeat();
    if (this.reconnectTimer) {
      clearTimeout(this.reconnectTimer);
      this.reconnectTimer = null;
    }
    this.socket?.destroy();
    this.socket = null;
  }

  private onData(chunk: Buffer): void {
    this.buffer = Buffer.concat([this.buffer, chunk]);
    while (this.buffer.length >= 4) {
      const frameLen = this.buffer.readUInt32BE(0);
      if (this.buffer.length < 4 + frameLen) {
        return;
      }
      const payload = this.buffer.subarray(4, 4 + frameLen).toString('utf8');
      this.buffer = this.buffer.subarray(4 + frameLen);

      const env = JSON.parse(payload) as MessageEnvelope;
      if (env.id && this.pending.has(env.id)) {
        const entry = this.pending.get(env.id)!;
        this.pending.delete(env.id);
        if (entry.timer) {
          clearTimeout(entry.timer);
        }
        if (env.error) {
          entry.reject(new Error(env.error.message));
        } else {
          entry.resolve(env.result);
        }
      } else if (env.method) {
        this.emit('event', env);
      }
    }
  }
}
