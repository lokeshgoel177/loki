import * as vscode from 'vscode';

export interface EditorContextPayload {
  file: string;
  line: number;
  character: number;
  selection: string;
  diagnostics: Array<{ message: string; severity: number; line: number }>;
  symbols: string[];
}

export async function collectEditorContext(): Promise<EditorContextPayload | null> {
  const editor = vscode.window.activeTextEditor;
  if (!editor) {
    return null;
  }

  const doc = editor.document;
  const pos = editor.selection.active;
  const selection = doc.getText(editor.selection);

  const diags = vscode.languages.getDiagnostics(doc.uri).map((d) => ({
    message: d.message,
    severity: d.severity,
    line: d.range.start.line + 1,
  }));

  const rawSymbols = await vscode.commands.executeCommand<vscode.SymbolInformation[]>(
    'vscode.executeWorkspaceSymbolProvider',
    ''
  );
  const symbols = (rawSymbols ?? []).slice(0, 25).map((s) => s.name);

  return {
    file: doc.uri.fsPath,
    line: pos.line + 1,
    character: pos.character + 1,
    selection,
    diagnostics: diags,
    symbols,
  };
}
