import * as vscode from 'vscode';
import { IpcClient } from './ipcClient';
import { LokiSidebarProvider } from './sidebarProvider';
import { LOKI_DIFF_SCHEME, LokiDiffContentProvider, openProposedDiff } from './diffProvider';
import { collectEditorContext } from './contextProvider';

export async function activate(context: vscode.ExtensionContext): Promise<void> {
  const wsRoot = vscode.workspace.workspaceFolders?.[0]?.uri.fsPath;
  const client = new IpcClient(undefined, wsRoot ? `${wsRoot}/bin` : undefined);
  const sidebar = new LokiSidebarProvider(client);
  const diffProvider = new LokiDiffContentProvider();

  const statusBar = vscode.window.createStatusBarItem(vscode.StatusBarAlignment.Left, 100);
  statusBar.text = '$(terminal) Loki: disconnected';
  statusBar.command = 'loki.quickMenu';
  statusBar.show();

  client.on('connected', () => {
    statusBar.text = '$(terminal) Loki: connected';
  });
  client.on('disconnected', () => {
    statusBar.text = '$(terminal) Loki: disconnected';
  });

  context.subscriptions.push(
    statusBar,
    vscode.workspace.registerTextDocumentContentProvider(LOKI_DIFF_SCHEME, diffProvider),
    vscode.window.registerWebviewViewProvider('loki.chatView', sidebar),
    vscode.commands.registerCommand('loki.quickMenu', async () => {
      try {
        await client.connect();
        const sessions = await client.call<Array<{ id: string; state: string; working_dir: string }>>('session.list');
        const picks = sessions.map((s) => ({
          label: s.id,
          description: `${s.state} — ${s.working_dir}`,
        }));
        picks.unshift({ label: '+ New Session', description: 'Create a new Loki session' });

        const chosen = await vscode.window.showQuickPick(picks, { placeHolder: 'Select or create a Loki session' });
        if (!chosen) {
          return;
        }
        if (chosen.label === '+ New Session') {
          const cwd = vscode.workspace.workspaceFolders?.[0]?.uri.fsPath ?? '';
          const res = await client.call<{ session_id: string }>('session.create', { working_dir: cwd });
          sidebar.setActiveSession(res.session_id);
        } else {
          await client.call('session.attach', { session_id: chosen.label, after_seq_id: 0 });
          sidebar.setActiveSession(chosen.label);
        }
      } catch (err) {
        vscode.window.showErrorMessage(`Loki IPC error: ${String(err)}`);
      }
    }),
    vscode.commands.registerCommand('loki.sendContext', async () => {
      const ctxPayload = await collectEditorContext();
      if (!ctxPayload) {
        vscode.window.showInformationMessage('No active editor found.');
        return;
      }
      vscode.window.showInformationMessage(`Loki collected context from ${ctxPayload.file}:${ctxPayload.line}`);
    }),
    vscode.commands.registerCommand('loki.openDiff', async (fileUri: vscode.Uri, proposed: string, title: string) => {
      if (fileUri && typeof proposed === 'string') {
        await openProposedDiff(diffProvider, fileUri, proposed, title || 'Loki Proposed Diff');
      }
    }),
    { dispose: () => client.dispose() }
  );

  client.connect().catch(() => {
    // Daemon may not be running yet; quickMenu will retry on demand.
  });
}

export function deactivate(): void {}
