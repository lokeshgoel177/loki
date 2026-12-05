import * as vscode from 'vscode';
import { IpcClient, MessageEnvelope } from './ipcClient';

export class LokiSidebarProvider implements vscode.WebviewViewProvider {
  private view?: vscode.WebviewView;
  private activeSessionId = '';

  constructor(private readonly client: IpcClient) {
    this.client.on('event', (env: MessageEnvelope) => {
      this.view?.webview.postMessage({ type: 'daemonEvent', env });
    });
  }

  public setActiveSession(sessionId: string): void {
    this.activeSessionId = sessionId;
    this.view?.webview.postMessage({ type: 'sessionChanged', sessionId });
  }

  public resolveWebviewView(webviewView: vscode.WebviewView): void {
    this.view = webviewView;
    webviewView.webview.options = { enableScripts: true };
    webviewView.webview.html = this.getHtml();

    webviewView.webview.onDidReceiveMessage(async (msg) => {
      if (msg.type === 'sendPrompt') {
        try {
          await this.client.connect();
          if (!this.activeSessionId) {
            const cwd = vscode.workspace.workspaceFolders?.[0]?.uri.fsPath ?? '';
            const res = await this.client.call<{ session_id: string }>('session.create', { working_dir: cwd });
            this.activeSessionId = res.session_id;
            this.view?.webview.postMessage({ type: 'sessionChanged', sessionId: this.activeSessionId });
          }
          await this.client.call('session.prompt', {
            session_id: this.activeSessionId,
            prompt: msg.prompt,
          });
        } catch (err) {
          this.view?.webview.postMessage({
            type: 'daemonEvent',
            env: { method: 'session.failed', params: { error: String(err) } },
          });
        }
      } else if (msg.type === 'listSessions') {
        const sessions = await this.client.call('session.list');
        this.view?.webview.postMessage({ type: 'sessionsList', sessions });
      }
    });
  }

  private getHtml(): string {
    return `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="UTF-8" />
<style>
  body { font-family: var(--vscode-font-family); padding: 8px; color: var(--vscode-foreground); }
  #log { white-space: pre-wrap; height: 70vh; overflow-y: auto; border: 1px solid var(--vscode-panel-border); padding: 6px; margin-bottom: 8px; }
  #prompt { width: 100%; box-sizing: border-box; padding: 6px; }
</style>
</head>
<body>
  <div><strong>Loki Agent</strong> <span id="sess"></span></div>
  <div id="log"></div>
  <input id="prompt" type="text" placeholder="Ask Loki..." />
  <script>
    const vscode = acquireVsCodeApi();
    const log = document.getElementById('log');
    const promptInput = document.getElementById('prompt');
    const sessLabel = document.getElementById('sess');

    promptInput.addEventListener('keydown', (e) => {
      if (e.key === 'Enter' && promptInput.value.trim()) {
        const text = promptInput.value.trim();
        log.textContent += '\\nYou: ' + text + '\\n';
        vscode.postMessage({ type: 'sendPrompt', prompt: text });
        promptInput.value = '';
      }
    });

    window.addEventListener('message', (event) => {
      const m = event.data;
      if (m.type === 'sessionChanged') {
        sessLabel.textContent = '(' + m.sessionId + ')';
      } else if (m.type === 'daemonEvent') {
        const ev = m.env;
        if (ev.method === 'message.delta' && ev.params?.delta) {
          log.textContent += ev.params.delta;
        } else if (ev.method === 'tool.started') {
          log.textContent += '\\n[tool] ' + (ev.params?.tool || '') + '...\\n';
        } else if (ev.method === 'tool.completed') {
          log.textContent += '[tool] ' + (ev.params?.tool || '') + ' done\\n';
        } else if (ev.method === 'tool.error') {
          log.textContent += '[tool error] ' + (ev.params?.error || '') + '\\n';
        } else if (ev.method === 'session.failed') {
          log.textContent += '\\n[error] ' + (ev.params?.error || 'unknown error') + '\\n';
        } else if (ev.method === 'session.finished') {
          log.textContent += '\\n';
        }
      }
    });
  </script>
</body>
</html>`;
  }
}
