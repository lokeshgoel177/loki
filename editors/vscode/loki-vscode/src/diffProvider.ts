import * as vscode from 'vscode';

export const LOKI_DIFF_SCHEME = 'loki-proposed';

export class LokiDiffContentProvider implements vscode.TextDocumentContentProvider {
  private contents = new Map<string, string>();
  private emitter = new vscode.EventEmitter<vscode.Uri>();
  public readonly onDidChange = this.emitter.event;

  public setProposedContent(uri: vscode.Uri, content: string): void {
    this.contents.set(uri.toString(), content);
    this.emitter.fire(uri);
  }

  public provideTextDocumentContent(uri: vscode.Uri): string {
    return this.contents.get(uri.toString()) ?? '';
  }
}

export async function openProposedDiff(
  provider: LokiDiffContentProvider,
  targetFile: vscode.Uri,
  proposedText: string,
  title: string
): Promise<void> {
  const rightUri = targetFile.with({ scheme: LOKI_DIFF_SCHEME });
  provider.setProposedContent(rightUri, proposedText);
  await vscode.commands.executeCommand('vscode.diff', targetFile, rightUri, title);
}
