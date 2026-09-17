export function nodeTitle(node) {
  const props = node?.properties || {};
  return String(props.name ?? props.title ?? node?.labels?.[0] ?? `Node ${node?.id ?? '?'}`);
}

export function isWriteQuery(query) {
  const withoutComments = String(query || '')
    .replace(/\/\*[\s\S]*?\*\//g, ' ')
    .replace(/\/\/.*$/gm, '');
  const withoutLiterals = withoutComments
    .replace(/'(?:\\.|''|[^'])*'/g, ' ')
    .replace(/"(?:\\.|""|[^"])*"/g, ' ')
    .replace(/`(?:``|[^`])*`/g, ' ');
  return /\b(?:CREATE|MERGE|DELETE|SET|REMOVE|FOREACH|DROP|ALTER|RENAME|GRANT|REVOKE)\b/i.test(withoutLiterals)
    || /\bCALL\s+[A-Za-z_][\w.]*(?:create|drop|delete|set|remove|alter|grant|revoke)[\w.]*/i.test(withoutLiterals);
}

export function mergeGraphs(base, addition) {
  const nodes = new Map(base.nodes.map((node) => [String(node.id), node]));
  const relationships = new Map(base.relationships.map((rel) => [String(rel.id), rel]));
  for (const node of addition.nodes || []) nodes.set(String(node.id), node);
  for (const rel of addition.relationships || []) relationships.set(String(rel.id), rel);
  return { nodes: [...nodes.values()], relationships: [...relationships.values()] };
}

export function focusedNodes(graph, selected, maxNodes = 1200) {
  const nodes = new Map(graph.nodes.map((node) => [String(node.id), node]));
  const adjacency = new Map();
  for (const rel of graph.relationships) {
    const start = String(rel.start);
    const end = String(rel.end);
    if (!adjacency.has(start)) adjacency.set(start, []);
    if (!adjacency.has(end)) adjacency.set(end, []);
    adjacency.get(start).push(end);
    adjacency.get(end).push(start);
  }
  const seed = selected?.kind === 'node' && nodes.has(selected.id) ? selected.id : String(graph.nodes[0]?.id);
  const chosen = new Set();
  const queue = seed && nodes.has(seed) ? [seed] : [];
  while (queue.length && chosen.size < maxNodes) {
    const id = queue.shift();
    if (chosen.has(id)) continue;
    chosen.add(id);
    for (const neighbor of adjacency.get(id) || []) {
      if (!chosen.has(neighbor) && queue.length + chosen.size < maxNodes) queue.push(neighbor);
    }
  }
  for (const node of graph.nodes) {
    if (chosen.size >= maxNodes) break;
    chosen.add(String(node.id));
  }
  return graph.nodes.filter((node) => chosen.has(String(node.id)));
}
