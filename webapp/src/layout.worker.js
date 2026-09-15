import { forceCenter, forceCollide, forceLink, forceManyBody, forceSimulation, forceX, forceY } from 'd3-force';

function forceAvoidNodeEdges(edges, padding = 92) {
  let nodes = [];
  let nodeById = new Map();

  function force(alpha) {
    for (const edge of edges) {
      const source = typeof edge.source === 'object' ? edge.source : nodeById.get(String(edge.source));
      const target = typeof edge.target === 'object' ? edge.target : nodeById.get(String(edge.target));
      if (!source || !target || source === target) continue;
      const dx = target.x - source.x;
      const dy = target.y - source.y;
      const lengthSquared = dx * dx + dy * dy;
      if (lengthSquared < 1) continue;
      for (const node of nodes) {
        if (node === source || node === target) continue;
        const projection = Math.max(0, Math.min(1, ((node.x - source.x) * dx + (node.y - source.y) * dy) / lengthSquared));
        const closestX = source.x + projection * dx;
        const closestY = source.y + projection * dy;
        let awayX = node.x - closestX;
        let awayY = node.y - closestY;
        let distance = Math.sqrt(awayX * awayX + awayY * awayY);
        if (distance < 0.001) {
          awayX = -dy;
          awayY = dx;
          distance = Math.sqrt(awayX * awayX + awayY * awayY) || 1;
        }
        if (distance >= padding) continue;
        const strength = ((padding - distance) / padding) * alpha * 2.8;
        node.vx += (awayX / distance) * strength;
        node.vy += (awayY / distance) * strength;
      }
    }
  }

  force.initialize = (nextNodes) => {
    nodes = nextNodes;
    nodeById = new Map(nodes.map((node) => [String(node.id), node]));
  };
  return force;
}

function naturalIdSort(a, b) {
  return String(a).localeCompare(String(b), undefined, { numeric: true });
}

function seedConnectedLayout(nodes, edges, width, height) {
  const adjacency = new Map(nodes.map((node) => [String(node.id), new Set()]));
  const indegree = new Map(nodes.map((node) => [String(node.id), 0]));
  for (const edge of edges) {
    const source = String(edge.source);
    const target = String(edge.target);
    if (!adjacency.has(source) || !adjacency.has(target)) continue;
    adjacency.get(source).add(target);
    adjacency.get(target).add(source);
    indegree.set(target, indegree.get(target) + 1);
  }

  const components = [];
  const visited = new Set();
  for (const node of nodes) {
    const start = String(node.id);
    if (visited.has(start)) continue;
    const component = [];
    const queue = [start];
    visited.add(start);
    while (queue.length) {
      const id = queue.shift();
      component.push(id);
      for (const neighbor of adjacency.get(id) || []) {
        if (!visited.has(neighbor)) {
          visited.add(neighbor);
          queue.push(neighbor);
        }
      }
    }
    components.push(component.sort(naturalIdSort));
  }

  const nodeRadius = 58;
  const rankSpacing = 190;
  const rowSpacing = 132;
  const gap = 140;
  const layouts = components.map((component) => {
    const roots = component.filter((id) => indegree.get(id) === 0);
    const rank = new Map();
    const queue = (roots.length ? roots : [component[0]]).sort(naturalIdSort);
    queue.forEach((id) => rank.set(id, 0));
    while (queue.length) {
      const id = queue.shift();
      const nextRank = rank.get(id) + 1;
      for (const neighbor of [...(adjacency.get(id) || [])].sort(naturalIdSort)) {
        if (!rank.has(neighbor)) {
          rank.set(neighbor, nextRank);
          queue.push(neighbor);
        }
      }
    }
    let fallbackRank = Math.max(0, ...rank.values()) + 1;
    for (const id of component) {
      if (!rank.has(id)) rank.set(id, fallbackRank++);
    }

    const byRank = new Map();
    for (const id of component) {
      const value = rank.get(id);
      if (!byRank.has(value)) byRank.set(value, []);
      byRank.get(value).push(id);
    }
    const orderedRanks = [...byRank.keys()].sort((a, b) => a - b);
    const orderIndex = new Map();
    const firstRank = byRank.get(orderedRanks[0]) || [];
    firstRank.sort(naturalIdSort);
    firstRank.forEach((id, index) => orderIndex.set(id, index));
    for (let rankIndex = 1; rankIndex < orderedRanks.length; rankIndex += 1) {
      const current = byRank.get(orderedRanks[rankIndex]) || [];
      current.sort((a, b) => {
        const score = (id) => {
          const neighbors = [...(adjacency.get(id) || [])].filter((neighbor) => orderIndex.has(neighbor));
          if (!neighbors.length) return Number.MAX_SAFE_INTEGER;
          return neighbors.reduce((sum, neighbor) => sum + orderIndex.get(neighbor), 0) / neighbors.length;
        };
        return score(a) - score(b) || naturalIdSort(a, b);
      });
      current.forEach((id, index) => orderIndex.set(id, index));
    }
    const maxRank = orderedRanks[orderedRanks.length - 1] || 0;
    const maxRows = Math.max(...orderedRanks.map((value) => byRank.get(value)?.length || 0));
    return { byRank, orderedRanks, width: maxRank * rankSpacing + nodeRadius * 2, height: Math.max(nodeRadius * 2, (maxRows - 1) * rowSpacing + nodeRadius * 2) };
  });
  const totalWidth = layouts.reduce((sum, layout) => sum + layout.width, 0) + Math.max(0, layouts.length - 1) * gap;
  const componentColumns = totalWidth <= width - 80 ? layouts.length : Math.max(1, Math.ceil(Math.sqrt(layouts.length)));
  const positions = new Map();
  let cursorX = componentColumns === layouts.length ? (width - totalWidth) / 2 : 40;
  let cursorY = 40;
  let rowHeight = 0;
  layouts.forEach((layout, componentIndex) => {
    if (componentColumns !== layouts.length && componentIndex > 0 && componentIndex % componentColumns === 0) {
      cursorX = 40;
      cursorY += rowHeight + gap;
      rowHeight = 0;
    }
    const centerY = cursorY + layout.height / 2;
    for (const [rankIndex, ids] of layout.byRank) {
      const startY = centerY - ((ids.length - 1) * rowSpacing) / 2;
      const x = cursorX + rankIndex * rankSpacing;
      ids.forEach((id, index) => positions.set(id, { x, y: startY + index * rowSpacing - nodeRadius }));
    }
    cursorX += layout.width + gap;
    rowHeight = Math.max(rowHeight, layout.height);
  });
  return positions;
}

self.onmessage = (event) => {
  const { nodes: inputNodes, edges, width, height, rearrange } = event.data;
  const seeded = seedConnectedLayout(inputNodes, edges, width, height);
  const nodes = inputNodes.map((node, index) => {
    const seed = seeded.get(String(node.id)) || { x: width / 2 + (index % 5) * 150, y: height / 2 + Math.floor(index / 5) * 150 };
    return {
      ...node,
      x: Number.isFinite(node.x) && !rearrange ? node.x : seed.x,
      y: Number.isFinite(node.y) && !rearrange ? node.y : seed.y,
      layoutX: seed.x,
      layoutY: seed.y,
    };
  });
  const locked = new Set(nodes.filter((node) => node.locked && !rearrange).map((node) => node.id));
  if (!rearrange) {
    for (const node of nodes) {
      if (locked.has(node.id)) { node.fx = node.x; node.fy = node.y; }
    }
  }
  if (rearrange) {
    self.postMessage(nodes.map((node) => ({ id: node.id, x: node.layoutX, y: node.layoutY })));
    return;
  }
  const simulation = forceSimulation(nodes)
    .force('link', forceLink(edges).id((node) => node.id).distance(175).strength(0.8))
    .force('charge', forceManyBody().strength(-220).distanceMax(800))
    .force('collide', forceCollide(72).iterations(8))
    .force('avoidEdges', forceAvoidNodeEdges(edges, 70))
    .force('x', forceX((node) => node.layoutX).strength(0.16))
    .force('y', forceY((node) => node.layoutY).strength(0.16))
    .force('center', forceCenter(width / 2, height / 2).strength(0.015))
    .stop();
  for (let tick = 0; tick < (rearrange ? 360 : 180); tick += 1) simulation.tick();
  self.postMessage(nodes.map((node) => ({ id: node.id, x: node.x, y: node.y })));
};
