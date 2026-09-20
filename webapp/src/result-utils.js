function exportableResult(result) {
  return {
    columns: result?.columns || [],
    rows: result?.rows || [],
    graph: result?.graph || { nodes: [], relationships: [] },
    offset: result?.offset || 0,
    limit: result?.limit || 0,
    totalRows: result?.totalRows ?? result?.rows?.length ?? 0,
    hasMore: Boolean(result?.hasMore),
    canPage: result?.canPage !== false,
    serverLimit: result?.serverLimit || 0,
    truncated: Boolean(result?.truncated),
    mutated: Boolean(result?.mutated),
  };
}

export function resultToJSON(result) {
  return JSON.stringify(exportableResult(result), null, 2);
}

function csvValue(value) {
  if (value === null || value === undefined) return '';
  const text = typeof value === 'object' ? JSON.stringify(value) : String(value);
  return /[",\r\n]/.test(text) ? `"${text.replaceAll('"', '""')}"` : text;
}

export function resultToCSV(result) {
  const columns = result?.columns || [];
  const rows = result?.rows || [];
  return [
    columns.map(csvValue).join(','),
    ...rows.map((row) => columns.map((_column, index) => csvValue(row[index])).join(',')),
  ].join('\r\n') + '\r\n';
}

export function downloadText(filename, content, mimeType) {
  const blob = new Blob([content], { type: mimeType });
  const url = URL.createObjectURL(blob);
  const link = document.createElement('a');
  link.href = url;
  link.download = filename;
  document.body.append(link);
  link.click();
  link.remove();
  setTimeout(() => URL.revokeObjectURL(url), 0);
}
