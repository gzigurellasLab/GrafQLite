import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { createRoot } from 'react-dom/client';
import { I18nProvider, useI18n } from './i18n.js';
import { api } from './api.js';
import { mergeGraphs, nodeTitle } from './graph-utils.js';
import { nodeDraftKey, relationshipDraftKey, validateNodeDraft, validateRelationshipDraft } from './editor-utils.js';
import { AlertIcon, ArrowDownIcon, CheckIcon, ChevronLeftIcon, GearIcon, LockIcon, MoonIcon, PlusIcon, SunIcon, SyncIcon, TrashIcon, UndoIcon, XIcon } from '@primer/octicons-react';
import {
  Background, BackgroundVariant, Controls, MarkerType, MiniMap, Panel, ReactFlow,
  useEdgesState, useNodesState,
} from '@xyflow/react';
import {
  DEFAULT_RELATIONSHIP_LIMIT, STREAM_CHUNK_SIZE, CanvasSkeleton, ConnectionNodeCard,
  ExploreSkeleton, FieldLabel, GraphMark, GraphNode, LocalePicker, ManualPanel, NodeEditor,
  NodeTable, QueryPanel, ResizeHandle, SettingsPanel, TableToolbar, clampSize, graphToFlow,
  readStoredSize,
} from './components.jsx';
import '@xyflow/react/dist/style.css';
import './styles.css';
function App() {
  const { t } = useI18n();
  const [nodes, setNodes, onNodesChange] = useNodesState([]);
  const [edges, setEdges, onEdgesChange] = useEdgesState([]);
  const [graph, setGraph] = useState({ nodes: [], relationships: [] });
  const graphRef = useRef(graph);
  const [positions, setPositions] = useState({});
  const positionsRef = useRef({});
  const workerRef = useRef(null);
  const layoutRequest = useRef(0);
  const [selected, setSelected] = useState(null);
  const [pendingConnection, setPendingConnection] = useState(null);
  const [sourceDetailsOpen, setSourceDetailsOpen] = useState(false);
  const [targetDetailsOpen, setTargetDetailsOpen] = useState(false);
  const [status, setStatus] = useState({ text: '', error: false, duration: 0, id: 0 });
  const statusTimerRef = useRef(null);
  const statusSequenceRef = useRef(0);
  const [overview, setOverview] = useState({ nodes: 0, relationships: 0, labels: [], types: [], readOnly: false });
  const [schema, setSchema] = useState({ observed: { labels: [], relationships: [] }, manual: { version: 1, labels: {}, relationships: {} } });
  const [leftOpen, setLeftOpen] = useState(false);
  const [leftMode, setLeftMode] = useState('explore');
  const [settingsOpen, setSettingsOpen] = useState(false);
  const [visibleTypes, setVisibleTypes] = useState(null);
  const [showEdgeLabels, setShowEdgeLabels] = useState(false);
  const [edgeStyle, setEdgeStyle] = useState(() => (typeof localStorage !== 'undefined' && localStorage.getItem('grafqlite.edgeStyle')) || 'smoothstep');
  const [theme, setTheme] = useState(() => (typeof localStorage !== 'undefined' && localStorage.getItem('grafqlite.theme')) || 'dark-purple');
  const [queryOpen, setQueryOpen] = useState(false);
  const [history, setHistory] = useState([]);
  const [queryResult, setQueryResult] = useState(null);
  const [queryTableNodes, setQueryTableNodes] = useState(null);
  const [newNodeOpen, setNewNodeOpen] = useState(false);
  const [newNode, setNewNode] = useState({ labels: '', properties: '{}' });
  const [editNode, setEditNode] = useState({ labels: '', properties: '{}' });
  const [editRelationship, setEditRelationship] = useState('{}');
  const [editRelationshipType, setEditRelationshipType] = useState('RELATED_TO');
  const [connection, setConnection] = useState({ type: 'RELATED_TO', properties: '{}', target: '' });
  const [filter, setFilter] = useState({ labels: [], q: '', offset: 0 });
  const [sampleInfo, setSampleInfo] = useState({ hasMore: false, offset: 0 });
  const [tableRefreshToken, setTableRefreshToken] = useState(0);
  const [tableViewOpen, setTableViewOpen] = useState(true);
  const [initialLoading, setInitialLoading] = useState(true);
  const [neighborOffset, setNeighborOffset] = useState(0);
  const [dataChanged, setDataChanged] = useState(false);
  const [lastMutation, setLastMutation] = useState(null);
  const flowApi = useRef(null);
  const [leftWidth, setLeftWidth] = useState(() => readStoredSize('grafqlite.leftWidth', 280));
  const [rightWidth, setRightWidth] = useState(() => readStoredSize('grafqlite.rightWidth', 310));
  const [queryHeight, setQueryHeight] = useState(() => readStoredSize('grafqlite.queryHeight', 320));
  const streamRunRef = useRef(0);

  const setMessage = useCallback((text, error = false, persist = false) => {
    if (statusTimerRef.current) {
      clearTimeout(statusTimerRef.current);
      statusTimerRef.current = null;
    }
    const duration = persist ? 0 : error ? 6000 : 3600;
    const id = ++statusSequenceRef.current;
    setStatus({ text, error, duration, id });
    if (text && !persist) {
      statusTimerRef.current = setTimeout(() => {
        setStatus({ text: '', error: false, duration: 0, id: ++statusSequenceRef.current });
        statusTimerRef.current = null;
      }, duration);
    }
  }, []);
  useEffect(() => () => {
    if (statusTimerRef.current) clearTimeout(statusTimerRef.current);
  }, []);
  const selectedNode = selected?.kind === 'node' ? graph.nodes.find((node) => String(node.id) === selected.id) : null;
  const selectedEdge = selected?.kind === 'rel' ? graph.relationships.find((rel) => String(rel.id) === selected.id) : null;
  const nodeDirty = Boolean(selectedNode && nodeDraftKey(editNode) !== nodeDraftKey({ labels: selectedNode.labels.join(', '), properties: JSON.stringify(selectedNode.properties || {}, null, 2) }));
  const relationshipDirty = Boolean(selectedEdge && relationshipDraftKey({ type: editRelationshipType, properties: editRelationship }) !== relationshipDraftKey({ type: selectedEdge.type, properties: JSON.stringify(selectedEdge.properties || {}, null, 2) }));
  const newNodeDirty = Boolean(newNode.labels.trim() || newNode.properties.trim() !== '{}');
  const connectionDirty = Boolean(pendingConnection && (connection.target !== pendingConnection.end || connection.type !== 'RELATED_TO' || connection.properties.trim() !== '{}'));
  const inspectorDirty = nodeDirty || relationshipDirty || newNodeDirty || connectionDirty;

  const layoutGraph = useCallback((nextGraph, rearrange = false) => {
    if (workerRef.current) workerRef.current.terminate();
    const worker = new Worker(new URL('./layout.worker.js', import.meta.url), { type: 'module' });
    workerRef.current = worker;
    const request = ++layoutRequest.current;
    const known = positionsRef.current;
    worker.onmessage = (event) => {
      if (request !== layoutRequest.current) return;
      const next = { ...known };
      for (const item of event.data) next[String(item.id)] = { x: item.x, y: item.y };
      positionsRef.current = next; setPositions(next); worker.terminate();
      requestAnimationFrame(() => flowApi.current?.fitView({ padding: 0.2, duration: 250 }));
    };
    worker.postMessage({ nodes: nextGraph.nodes.map((node) => ({ id: String(node.id), group: node.labels?.[0] || '(unlabeled)', ...(known[String(node.id)] || {}), locked: Boolean(known[String(node.id)]) })), edges: nextGraph.relationships.map((rel) => ({ source: String(rel.start), target: String(rel.end) })), width: 1200, height: 760, rearrange });
  }, []);

  const applyGraph = useCallback((next, { merge = false, rearrange = false, layout = true } = {}) => {
    const value = merge ? mergeGraphs(graphRef.current, next) : next;
    graphRef.current = value;
    setGraph(value);
    if (layout) layoutGraph(value, rearrange);
    if (selected && !value.nodes.some((node) => String(node.id) === selected.id) && !value.relationships.some((rel) => String(rel.id) === selected.id)) setSelected(null);
  }, [layoutGraph, selected]);

  const loadOverview = useCallback(async () => { const value = await api('/api/overview'); setOverview(value); return value; }, []);
  const loadSchema = useCallback(async () => { setSchema(await api('/api/schema')); }, []);
  const loadSample = useCallback(async (nextFilter = filter, replace = true) => { setQueryTableNodes(null); streamRunRef.current += 1; const params = new URLSearchParams({ q: nextFilter.q, offset: String(nextFilter.offset), limit: '50' }); for (const label of nextFilter.labels) params.append('label', label); const response = await api(`/api/explore?${params}`); applyGraph(response.graph, { merge: !replace }); setSampleInfo({ hasMore: response.hasMore, offset: response.offset }); }, [applyGraph, filter]);

  const loadConnectedGraph = useCallback(async () => {
    const run = ++streamRunRef.current;
    applyGraph({ nodes: [], relationships: [] }, { layout: false });
    let offset = 0;
    while (run === streamRunRef.current) {
      const response = await api('/api/connected?offset=' + offset + '&limit=' + STREAM_CHUNK_SIZE);
      if (run !== streamRunRef.current) return;
      applyGraph(response.graph, { merge: offset > 0, layout: offset === 0 });
      offset += response.limit;
      if (!response.hasMore) {
        let nodeOffset = 0;
        let nodesMore = true;
        while (run === streamRunRef.current && nodesMore) {
          const nodeResponse = await api('/api/connected?nodes=1&offset=' + nodeOffset + '&limit=' + STREAM_CHUNK_SIZE);
          if (run !== streamRunRef.current) return;
          applyGraph(nodeResponse.graph, { merge: true, layout: false });
          nodeOffset += nodeResponse.limit;
          nodesMore = nodeResponse.hasMore;
          await new Promise((resolve) => setTimeout(resolve, 40));
        }
        return;
      }
      await new Promise((resolve) => setTimeout(resolve, 40));
    }
  }, [applyGraph]);

  const loadDefaultGraph = useCallback(async () => {
    const currentOverview = await loadOverview();
    await loadSchema();
    setTableViewOpen(true);
    setSelected(null);
    setQueryTableNodes(null);
    if (currentOverview.relationships > DEFAULT_RELATIONSHIP_LIMIT) {
      const run = ++streamRunRef.current;
      applyGraph({ nodes: [], relationships: [] }, { layout: false });
      const response = await api('/api/connected?offset=0&limit=' + DEFAULT_RELATIONSHIP_LIMIT);
      if (run !== streamRunRef.current) return;
      applyGraph(response.graph, { layout: true });
      setSampleInfo({ hasMore: false, offset: 0 });
      return;
    }
    await loadConnectedGraph();
  }, [applyGraph, loadConnectedGraph, loadOverview, loadSchema]);

  useEffect(() => { loadDefaultGraph().catch((error) => setMessage(error.message, true)).finally(() => setInitialLoading(false)); return () => { streamRunRef.current += 1; workerRef.current?.terminate(); }; }, []);
  useEffect(() => { const flow = graphToFlow(graph, positions, selected, visibleTypes, showEdgeLabels, edgeStyle); setNodes(flow.nodes); setEdges(flow.edges); }, [graph, positions, selected, visibleTypes, showEdgeLabels, edgeStyle, setNodes, setEdges]);
  useEffect(() => {
    if (selectedNode) setEditNode({ labels: selectedNode.labels.join(', '), properties: JSON.stringify(selectedNode.properties || {}, null, 2) });
    if (selectedEdge) {
      setEditRelationshipType(selectedEdge.type);
      setEditRelationship(JSON.stringify(selectedEdge.properties || {}, null, 2));
    }
  }, [selectedNode, selectedEdge]);
  useEffect(() => { setNeighborOffset(0); }, [selected?.id]);
  useEffect(() => { requestAnimationFrame(() => flowApi.current?.fitView({ padding: .2, duration: 180 })); }, [leftOpen]);

  const nodeTypes = useMemo(() => ({ graphNode: GraphNode }), []);
  const readOnly = overview.readOnly;
  const largeDataset = overview.relationships > DEFAULT_RELATIONSHIP_LIMIT;
  /** @type {any} */
  const workspaceStyle = { '--left-width': `${leftWidth}px`, '--right-width': `${rightWidth}px`, '--query-height': `${queryHeight}px` };
  const confirmDiscard = useCallback(() => !inspectorDirty || window.confirm(t('confirm.discardChanges')), [inspectorDirty, t]);
  const closeInspector = useCallback(() => {
    if (!confirmDiscard()) return false;
    setSelected(null);
    setPendingConnection(null);
    setNewNodeOpen(false);
    setNewNode({ labels: '', properties: '{}' });
    return true;
  }, [confirmDiscard]);
  const selectInspector = useCallback((next) => {
    if (!confirmDiscard()) return false;
    setSelected(next);
    return true;
  }, [confirmDiscard]);
  const refresh = async () => { if (!confirmDiscard()) return; try { setQueryTableNodes(null); if (filter.labels.length || filter.q) { await Promise.all([loadOverview(), loadSchema()]); await loadSample({ ...filter, offset: 0 }); } else await loadDefaultGraph(); setFilter((value) => ({ ...value, offset: 0 })); setDataChanged(false); setMessage(t('status.viewRefreshed')); } catch (error) { setMessage(error.message, true); } };
  const saveManual = async (manual) => { if (readOnly) { setMessage(t('status.readOnlyMutationBlocked'), true); return; } const saved = await api('/api/manual', { method: 'PUT', body: JSON.stringify(manual) }); setSchema((current) => ({ ...current, manual: saved })); };
  const onConnect = useCallback((params) => { if (readOnly) { setMessage(t('status.readOnlyMutationBlocked'), true); return; } if (!params.source || !params.target) return; setPendingConnection({ start: String(params.source), end: String(params.target) }); setConnection({ type: 'RELATED_TO', properties: '{}', target: String(params.target) }); setSourceDetailsOpen(false); setTargetDetailsOpen(false); }, [readOnly, setMessage, t]);
  const onNodeClick = useCallback((_event, node) => { setSettingsOpen(false); selectInspector({ kind: 'node', id: String(node.id) }); }, [selectInspector]);
  const onEdgeClick = useCallback((_event, edge) => { setSettingsOpen(false); selectInspector({ kind: 'rel', id: String(edge.id) }); }, [selectInspector]);
  const onPaneClick = useCallback(() => { closeInspector(); }, [closeInspector]);
  const onNodeDragStop = useCallback((_event, node) => { const next = { ...positionsRef.current, [node.id]: node.position }; positionsRef.current = next; setPositions(next); }, []);

  async function addNode() {
    if (readOnly) { setMessage(t('status.readOnlyMutationBlocked'), true); return; }
    const parsed = validateNodeDraft(newNode);
    if (parsed.error) { setMessage(t(`validation.${parsed.error}`, { value: parsed.value || '' }), true); return; }
    try {
      const response = await api('/api/nodes', { method: 'POST', body: JSON.stringify(parsed) });
      const created = { id: response.id, labels: parsed.labels, properties: parsed.properties };
      applyGraph(mergeGraphs(graph, { nodes: [created], relationships: [] }));
      setLastMutation({ label: t('undo.nodeAdded'), undo: async () => { await api(`/api/nodes/${created.id}`, { method: 'DELETE' }); applyGraph({ nodes: graphRef.current.nodes.filter((node) => String(node.id) !== String(created.id)), relationships: graphRef.current.relationships.filter((rel) => String(rel.start) !== String(created.id) && String(rel.end) !== String(created.id)) }); setTableRefreshToken((value) => value + 1); setMessage(t('status.undoComplete')); } });
      setNewNode({ labels: '', properties: '{}' }); setNewNodeOpen(false); setTableRefreshToken((value) => value + 1); await Promise.all([loadOverview(), loadSchema()]); setMessage(t('status.nodeAdded'));
    } catch (error) { setMessage(error.message, true); }
  }
  async function saveNode() {
    if (readOnly) { setMessage(t('status.readOnlyMutationBlocked'), true); return; }
    if (!selectedNode) return;
    const parsed = validateNodeDraft(editNode);
    if (parsed.error) { setMessage(t(`validation.${parsed.error}`, { value: parsed.value || '' }), true); return; }
    const before = { ...selectedNode, labels: [...selectedNode.labels], properties: { ...selectedNode.properties } };
    try {
      await api(`/api/nodes/${selectedNode.id}`, { method: 'PATCH', body: JSON.stringify(parsed) });
      const nextNode = { ...selectedNode, labels: parsed.labels, properties: parsed.properties };
      applyGraph({ nodes: graph.nodes.map((node) => String(node.id) === selected.id ? nextNode : node), relationships: graph.relationships });
      setLastMutation({ label: t('undo.nodeSaved'), undo: async () => { await api(`/api/nodes/${before.id}`, { method: 'PATCH', body: JSON.stringify({ labels: before.labels, properties: before.properties }) }); applyGraph({ nodes: graph.nodes.map((node) => String(node.id) === String(before.id) ? before : node), relationships: graph.relationships }); setTableRefreshToken((value) => value + 1); setEditNode({ labels: before.labels.join(', '), properties: JSON.stringify(before.properties || {}, null, 2) }); setMessage(t('status.undoComplete')); } });
      setTableRefreshToken((value) => value + 1); setMessage(t('status.nodeSaved')); await Promise.all([loadOverview(), loadSchema()]);
    } catch (error) { setMessage(error.message, true); }
  }
  async function removeNode() { if (readOnly) { setMessage(t('status.readOnlyMutationBlocked'), true); return; } if (!selectedNode || !window.confirm(t('confirm.removeNode', { id: selectedNode.id }))) return; try { await api(`/api/nodes/${selectedNode.id}`, { method: 'DELETE' }); setLastMutation(null); setSelected(null); applyGraph({ nodes: graph.nodes.filter((node) => String(node.id) !== selectedNode.id), relationships: graph.relationships.filter((rel) => String(rel.start) !== selectedNode.id && String(rel.end) !== selectedNode.id) }); setTableRefreshToken((value) => value + 1); await Promise.all([loadOverview(), loadSchema()]); setMessage(t('status.nodeRemoved')); } catch (error) { setMessage(error.message, true); } }
  async function createConnection() {
    if (readOnly) { setMessage(t('status.readOnlyMutationBlocked'), true); return; }
    if (!pendingConnection) return;
    const parsed = validateRelationshipDraft(connection);
    if (parsed.error) { setMessage(t(`validation.${parsed.error}`, { value: parsed.value || '' }), true); return; }
    try {
      const response = await api('/api/relationships', { method: 'POST', body: JSON.stringify({ start: pendingConnection.start, end: pendingConnection.end, ...parsed }) });
      const created = { id: response.id, start: pendingConnection.start, end: pendingConnection.end, type: parsed.type, properties: parsed.properties };
      applyGraph({ nodes: graph.nodes, relationships: [...graph.relationships, created] });
      setLastMutation({ label: t('undo.relationshipCreated'), undo: async () => { await api(`/api/relationships/${created.id}`, { method: 'DELETE' }); applyGraph({ nodes: graphRef.current.nodes, relationships: graphRef.current.relationships.filter((rel) => String(rel.id) !== String(created.id)) }); setMessage(t('status.undoComplete')); } });
      setPendingConnection(null); setMessage(t('status.relationshipCreated')); await Promise.all([loadOverview(), loadSchema()]);
    } catch (error) { setMessage(error.message, true); }
  }
  async function saveRelationship() {
    if (readOnly) { setMessage(t('status.readOnlyMutationBlocked'), true); return; }
    if (!selectedEdge) return;
    const parsed = validateRelationshipDraft({ type: editRelationshipType, properties: editRelationship });
    if (parsed.error) { setMessage(t(`validation.${parsed.error}`, { value: parsed.value || '' }), true); return; }
    const before = { ...selectedEdge, properties: { ...selectedEdge.properties } };
    try {
      const response = await api(`/api/relationships/${selectedEdge.id}`, { method: 'PATCH', body: JSON.stringify(parsed) });
      const saved = { ...selectedEdge, id: response.id || selectedEdge.id, type: parsed.type, properties: parsed.properties };
      applyGraph({ nodes: graph.nodes, relationships: graph.relationships.map((rel) => String(rel.id) === String(selectedEdge.id) ? saved : rel) });
      if (String(saved.id) !== String(selectedEdge.id)) setSelected({ kind: 'rel', id: String(saved.id) });
      setLastMutation({ label: t('undo.relationshipSaved'), undo: async () => { const undoResponse = await api(`/api/relationships/${saved.id}`, { method: 'PATCH', body: JSON.stringify({ type: before.type, properties: before.properties }) }); const restored = { ...before, id: undoResponse.id || before.id }; applyGraph({ nodes: graphRef.current.nodes, relationships: graphRef.current.relationships.map((rel) => String(rel.id) === String(saved.id) ? restored : rel) }); setSelected({ kind: 'rel', id: String(restored.id) }); setEditRelationshipType(restored.type); setEditRelationship(JSON.stringify(restored.properties || {}, null, 2)); setMessage(t('status.undoComplete')); } });
      setEditRelationshipType(parsed.type); setEditRelationship(JSON.stringify(parsed.properties, null, 2)); await loadSchema(); setMessage(t('status.relationshipSaved'));
    } catch (error) { setMessage(error.message, true); }
  }
  async function removeRelationship() {
    if (readOnly) { setMessage(t('status.readOnlyMutationBlocked'), true); return; }
    if (!selectedEdge || !window.confirm(t('confirm.removeRelationship', { type: selectedEdge.type }))) return;
    const removed = { ...selectedEdge, properties: { ...selectedEdge.properties } };
    try {
      await api(`/api/relationships/${selectedEdge.id}`, { method: 'DELETE' });
      setLastMutation({ label: t('undo.relationshipRemoved'), undo: async () => { const response = await api('/api/relationships', { method: 'POST', body: JSON.stringify({ start: removed.start, end: removed.end, type: removed.type, properties: removed.properties }) }); const restored = { ...removed, id: response.id }; applyGraph({ nodes: graphRef.current.nodes, relationships: [...graphRef.current.relationships, restored] }); setMessage(t('status.undoComplete')); } });
      setSelected(null); applyGraph({ nodes: graph.nodes, relationships: graph.relationships.filter((rel) => String(rel.id) !== selectedEdge.id) }); await Promise.all([loadOverview(), loadSchema()]); setMessage(t('status.relationshipRemoved'));
    } catch (error) { setMessage(error.message, true); }
  }
  async function expandNeighbors(direction = 'both') { if (!selectedNode) return; try { const response = await api(`/api/neighbors?id=${selectedNode.id}&direction=${direction}&offset=${neighborOffset}&limit=50`); applyGraph(response.graph, { merge: true }); setNeighborOffset(response.hasMore ? neighborOffset + 50 : 0); setMessage(response.hasMore ? t('status.neighborsRemain') : t('status.neighborsExpanded')); } catch (error) { setMessage(error.message, true); } }
  async function inspectTableNode(node) { if (!confirmDiscard()) return; try { streamRunRef.current += 1; const response = await api(`/api/neighbors?id=${node.id}&direction=both&offset=0&limit=50`); applyGraph(mergeGraphs(response.graph, { nodes: [node], relationships: [] }), { layout: true }); setTableViewOpen(false); setSelected({ kind: 'node', id: String(node.id) }); setMessage(t('status.neighborhoodLoaded')); } catch (error) { setMessage(error.message, true); } }
  function connectSelected() { if (readOnly) { setMessage(t('status.readOnlyMutationBlocked'), true); return; } if (selectedNode) { setPendingConnection({ start: String(selectedNode.id), end: String(selectedNode.id) }); setConnection({ type: 'RELATED_TO', properties: '{}', target: String(selectedNode.id) }); setSourceDetailsOpen(false); setTargetDetailsOpen(false); } }
  const deleteSelected = useCallback(() => { if (readOnly) { setMessage(t('status.readOnlyMutationBlocked'), true); return; } if (selected?.kind === 'node') removeNode(); if (selected?.kind === 'rel') removeRelationship(); }, [readOnly, selected, selectedNode, selectedEdge, setMessage, t]);
  async function undoLastMutation() {
    if (readOnly || !lastMutation) return;
    const action = lastMutation;
    try { await action.undo(); setLastMutation(null); await Promise.all([loadOverview(), loadSchema()]); } catch (error) { setMessage(error.message, true); }
  }
  useEffect(() => { if (typeof localStorage !== 'undefined') localStorage.setItem('grafqlite.theme', theme); }, [theme]);
  useEffect(() => { if (typeof localStorage !== 'undefined') localStorage.setItem('grafqlite.edgeStyle', edgeStyle); }, [edgeStyle]);
  useEffect(() => { if (typeof localStorage !== 'undefined') localStorage.setItem('grafqlite.leftWidth', String(leftWidth)); }, [leftWidth]);
  useEffect(() => { if (typeof localStorage !== 'undefined') localStorage.setItem('grafqlite.rightWidth', String(rightWidth)); }, [rightWidth]);
  useEffect(() => { if (typeof localStorage !== 'undefined') localStorage.setItem('grafqlite.queryHeight', String(queryHeight)); }, [queryHeight]);
  useEffect(() => { const onKeyDown = (event) => { if ((event.key === 'Delete' || event.key === 'Backspace') && !['INPUT', 'TEXTAREA', 'SELECT'].includes(document.activeElement?.tagName)) { event.preventDefault(); deleteSelected(); } if (event.key === 'Escape') { if (pendingConnection) { if (!confirmDiscard()) return; setPendingConnection(null); } setQueryOpen(false); setSettingsOpen(false); } }; window.addEventListener('keydown', onKeyDown); return () => window.removeEventListener('keydown', onKeyDown); }, [confirmDiscard, deleteSelected, pendingConnection]);
  useEffect(() => { const onBeforeUnload = (event) => { if (!inspectorDirty) return; event.preventDefault(); event.returnValue = ''; }; window.addEventListener('beforeunload', onBeforeUnload); return () => window.removeEventListener('beforeunload', onBeforeUnload); }, [inspectorDirty]);

  const selectLabel = async (label, event) => { if (!confirmDiscard()) return; const labels = event?.shiftKey ? (filter.labels.includes(label) ? filter.labels.filter((item) => item !== label) : [...filter.labels, label]) : [label]; const next = { labels, q: '', offset: 0 }; setFilter(next); setQueryTableNodes(null); setTableViewOpen(true); setSelected(null); if (largeDataset) return; try { await loadSample(next); } catch (error) { setMessage(error.message, true); } };
  const selectRelationshipType = async (type) => { if (!confirmDiscard()) return; const next = { ...filter, q: `${filter.q} type:${type}`.trim(), offset: 0 }; setFilter(next); setQueryTableNodes(null); setTableViewOpen(true); setSelected(null); if (largeDataset) return; try { await loadSample(next); } catch (error) { setMessage(error.message, true); } };
  const submitSearch = async (event) => { event.preventDefault(); if (!confirmDiscard()) return; const next = { ...filter, offset: 0 }; setFilter(next); setQueryTableNodes(null); setTableViewOpen(true); setSelected(null); if (largeDataset) return; try { await loadSample(next); } catch (error) { setMessage(error.message, true); } };
  const resultHandler = (result) => { setQueryResult(result); const resultNodes = result.graph?.nodes || []; const hasGraph = resultNodes.length || result.graph?.relationships?.length; if (hasGraph || result.rows?.length === 0) { setQueryTableNodes(resultNodes); setTableViewOpen(true); setSelected(null); applyGraph(hasGraph ? result.graph : { nodes: [], relationships: [] }, { layout: Boolean(hasGraph) }); } else setQueryTableNodes(null); setDataChanged(Boolean(result.mutated)); if (result.mutated) Promise.all([loadOverview(), loadSchema()]).catch((error) => setMessage(error.message, true)); };
  const openGraphSample = async () => {
    if (largeDataset && (filter.labels.length || filter.q)) {
      try {
        await loadSample(filter);
      } catch (error) {
        setMessage(error.message, true);
        return;
      }
    }
    if (!confirmDiscard()) return;
    setSelected(null);
    setTableViewOpen(false);
  };
  const pendingStartNode = pendingConnection && graph.nodes.find((node) => String(node.id) === pendingConnection.start);
  const pendingTargetNode = pendingConnection && graph.nodes.find((node) => String(node.id) === String(connection.target || pendingConnection.end));
  const panelTitle = pendingConnection ? t('inspector.createRelationship') : newNodeOpen ? t('inspector.newNode') : selectedNode ? t('inspector.node', { id: selectedNode.id }) : selectedEdge ? t('inspector.relationship', { type: selectedEdge.type, id: selectedEdge.id }) : '';
  /** @type {any} */
  const toastStyle = status.duration ? { '--toast-duration': `${status.duration}ms` } : undefined;
  return <div className={`app theme-${theme}`}>
    <header className="app-header"><div className="brand"><GraphMark /><h1>Graph Editor</h1></div><LocalePicker /><span className="subtitle">{t('app.subtitle')}</span><div className="header-actions">{readOnly && <span className="readonly-badge" role="status"><LockIcon size={16} aria-hidden="true" />{t('app.readOnlyIndicator')}</span>}{lastMutation && !readOnly && <button className="icon" onClick={undoLastMutation} title={t('undo.action', { label: lastMutation.label })} aria-label={t('undo.action', { label: lastMutation.label })}><UndoIcon size={16} /></button>}{dataChanged && <span className="stale-badge" role="status"><AlertIcon size={16} aria-hidden="true" />{t('app.databaseChanged')}</span>}<button className="icon theme-toggle" onClick={() => setTheme(theme === 'light' ? 'dark-purple' : 'light')} title={theme === 'light' ? t('settings.switchToDark') : t('settings.switchToLight')} aria-label={theme === 'light' ? t('settings.switchToDark') : t('settings.switchToLight')}>{theme === 'light' ? <MoonIcon size={16} /> : <SunIcon size={16} />}</button><button className="icon" onClick={() => setSettingsOpen(!settingsOpen)} title={t('settings.title')} aria-label={t('settings.title')}><GearIcon size={16} /></button><button className="icon" onClick={refresh} title={t('app.refresh')} aria-label={t('app.refresh')}><SyncIcon size={16} /></button></div></header>
    <main className={`workspace ${leftOpen ? '' : 'left-collapsed'} ${queryOpen ? 'query-open' : ''}`} style={workspaceStyle}>
      {initialLoading && <div className="initial-loading-overlay"><ExploreSkeleton /><CanvasSkeleton /></div>}
      {leftOpen && leftMode === 'explore' && <aside className="schema-panel"><div className="panel-top"><div><span className="eyebrow">{t('nav.database')}</span><h2>{t('nav.explore')}</h2></div><button className="icon small" onClick={() => setLeftOpen(false)} title={t('nav.close')} aria-label={t('nav.close')}><ChevronLeftIcon size={16} /></button></div><div className="sidebar-tabs"><button className="active" onClick={() => setLeftMode('explore')}>{t('nav.explore')}</button><button onClick={() => setLeftMode('manual')}>{t('nav.manual')}</button></div><form className="search-form" onSubmit={submitSearch}><input value={filter.q} onChange={(event) => setFilter({ ...filter, q: event.target.value })} placeholder={t('explore.searchPlaceholder')} /><button className="primary" type="submit">{t('explore.search')}</button></form><div className="db-stats"><div><strong>{overview.nodes}</strong><span>{t('explore.nodes')}</span></div><div><strong>{overview.relationships}</strong><span>{t('explore.relationships')}</span></div></div><div className="schema-heading"><span>{t('explore.labels')}</span><button onClick={() => { const next = { labels: [], q: '', offset: 0 }; setFilter(next); loadSample(next).catch((error) => setMessage(error.message, true)); }}>{t('explore.all')}</button></div><div className="schema-list">{overview.labels.map((item) => <button className={filter.labels.includes(item.name) ? 'schema-item active' : 'schema-item'} key={item.name} onClick={(event) => selectLabel(item.name, event)} title={t('explore.labelHelp')}><span className="schema-dot" />{item.name}<small>{item.count}</small></button>)}</div><div className="schema-heading"><span>{t('explore.relationshipTypes')}</span></div><div className="schema-list type-list">{overview.types.map((item) => <button className="type-chip" key={item.name} onClick={() => selectRelationshipType(item.name)} title={t('explore.relationshipTypeHelp')}>{item.name}<small>{item.count}</small></button>)}</div><div className="sample-nav">{(sampleInfo.hasMore || filter.offset > 0) && <button disabled={filter.offset === 0} onClick={() => { const next = { ...filter, offset: Math.max(0, filter.offset - 50) }; setFilter(next); loadSample(next).catch((error) => setMessage(error.message, true)); }}>{t('explore.previous')}</button>}<span>{filter.offset + 1}–{filter.offset + 50}</span>{sampleInfo.hasMore && <button onClick={() => { const next = { ...filter, offset: filter.offset + 50 }; setFilter(next); loadSample(next).catch((error) => setMessage(error.message, true)); }}>{t('explore.next')}</button>}</div><p className="panel-note">{t('explore.help')}</p></aside>}
      {leftOpen && leftMode === 'manual' && <aside className="schema-panel manual-sidebar"><ManualPanel schema={schema} onSave={saveManual} setMessage={setMessage} onClose={() => setLeftOpen(false)} onExplore={() => setLeftMode('explore')} readOnly={readOnly} /></aside>}
      <section className="canvas-wrap">
        {leftOpen && <ResizeHandle side="left" axis="x" label={t('layout.resizeSidebar')} onResize={(delta) => setLeftWidth((value) => clampSize(value + delta, 220, 440))} />}
        {(settingsOpen || pendingConnection || newNodeOpen || selectedNode || selectedEdge) && <ResizeHandle side="right" axis="x" label={t('layout.resizeInspector')} onResize={(delta) => setRightWidth((value) => clampSize(value - delta, 280, 500))} />}
        {!pendingConnection && !newNodeOpen && <TableToolbar leftOpen={leftOpen} onOpenExplore={() => setLeftOpen(true)} onBackToTable={!tableViewOpen ? () => { if (closeInspector()) setTableViewOpen(true); } : null} onNewNode={() => { if (readOnly) { setMessage(t('status.readOnlyMutationBlocked'), true); return; } if (!confirmDiscard()) return; setSelected(null); setNewNodeOpen(true); }} onRearrange={() => { setTableViewOpen(false); layoutGraph(graph, true); }} queryOpen={queryOpen} onToggleQuery={() => setQueryOpen(!queryOpen)} readOnly={readOnly} />}
        {tableViewOpen && !pendingConnection ? <NodeTable filter={filter} refreshToken={tableRefreshToken} onSelect={inspectTableNode} sourceNodes={queryTableNodes} sourceLabel={queryTableNodes !== null ? 'query' : 'database'} boundedSample={largeDataset} onOpenGraphSample={openGraphSample} /> : <ReactFlow nodes={nodes} edges={edges} nodeTypes={nodeTypes} onInit={(instance) => { flowApi.current = instance; }} onNodesChange={onNodesChange} onEdgesChange={onEdgesChange} onConnect={onConnect} onNodeClick={onNodeClick} onEdgeClick={onEdgeClick} onPaneClick={onPaneClick} onNodeDragStop={onNodeDragStop} fitView fitViewOptions={{ padding: .2 }} deleteKeyCode={null} nodesConnectable={!readOnly} nodesDraggable selectionOnDrag={false} snapToGrid snapGrid={[16, 16]} minZoom={.15} maxZoom={2.5} defaultEdgeOptions={{ type: 'smoothstep', markerEnd: { type: MarkerType.ArrowClosed } }}><Background variant={BackgroundVariant.Dots} gap={28} size={1.4} color="var(--canvas-grid)" /><Controls showInteractive={false} /><MiniMap nodeColor={(node) => node.selected ? 'var(--accent-bright)' : 'var(--minimap-node)'} maskColor="#080b1099" pannable zoomable /><Panel position="top-right" className="canvas-legend"><span className="legend-title">{t('canvas.legendTitle')}</span><span><i className="legend-dot output" />{t('canvas.output')}</span><span><i className="legend-dot input" />{t('canvas.input')}</span><span className="legend-help">{t('canvas.dragBody')}</span><span className="legend-help">{t('canvas.dragRelationship')}</span></Panel></ReactFlow>}
      </section>
      {settingsOpen && <SettingsPanel types={overview.types} visibleTypes={visibleTypes} setVisibleTypes={setVisibleTypes} showEdgeLabels={showEdgeLabels} setShowEdgeLabels={setShowEdgeLabels} edgeStyle={edgeStyle} setEdgeStyle={setEdgeStyle} onClose={() => setSettingsOpen(false)} />}
      {!settingsOpen && (pendingConnection || newNodeOpen || selectedNode || selectedEdge) && <aside className="inspector"><div className="panel-top"><div><span className="eyebrow">{t('inspector.title')}</span><h2>{panelTitle}{inspectorDirty && <span className="dirty-indicator" title={t('inspector.unsavedChanges')} aria-label={t('inspector.unsavedChanges')}>*</span>}</h2></div><div className="panel-actions">
        {newNodeOpen && <button className="icon small primary" onClick={addNode} disabled={readOnly} title={t('nodeEditor.addNode')} aria-label={t('nodeEditor.addNode')}><PlusIcon size={16} /></button>}
        {selectedNode && !pendingConnection && <><button className="icon small primary" onClick={saveNode} disabled={readOnly} title={t('nodeEditor.saveChanges')} aria-label={t('nodeEditor.saveChanges')}><CheckIcon size={16} /></button><button className="icon small danger" onClick={removeNode} disabled={readOnly} title={t('inspector.deleteNode')} aria-label={t('inspector.deleteNode')}><TrashIcon size={16} /></button></>}
        {selectedEdge && !pendingConnection && <><button className="icon small primary" onClick={saveRelationship} disabled={readOnly} title={t('inspector.save')} aria-label={t('inspector.save')}><CheckIcon size={16} /></button><button className="icon small danger" onClick={removeRelationship} disabled={readOnly} title={t('inspector.deleteRelationship')} aria-label={t('inspector.deleteRelationship')}><TrashIcon size={16} /></button></>}
        <button className="icon small" onClick={closeInspector} title={t('nav.close')} aria-label={t('nav.close')}><XIcon size={16} /></button>
      </div></div>
        {pendingConnection && <section className="connection-editor"><div className="connection-endpoints"><ConnectionNodeCard node={pendingStartNode} role={t('inspector.source')} readOnly expanded={sourceDetailsOpen} onToggle={() => setSourceDetailsOpen((value) => !value)} /><div className="connection-direction" aria-hidden="true"><ArrowDownIcon size={16} /></div><ConnectionNodeCard node={pendingTargetNode} role={t('inspector.target')} expanded={targetDetailsOpen} onToggle={() => setTargetDetailsOpen((value) => !value)} /></div><FieldLabel>{t('inspector.target')}</FieldLabel><select value={connection.target} onChange={(event) => { setConnection({ ...connection, target: event.target.value }); setPendingConnection({ ...pendingConnection, end: event.target.value }); }} disabled={readOnly}><option value="">{t('inspector.chooseNode')}</option>{graph.nodes.map((node) => <option key={node.id} value={node.id}>{nodeTitle(node)} · #{node.id}</option>)}</select><FieldLabel>{t('inspector.relationshipType')}</FieldLabel><input value={connection.type} onChange={(event) => setConnection({ ...connection, type: event.target.value })} disabled={readOnly} /><FieldLabel>{t('inspector.properties')}</FieldLabel><textarea value={connection.properties} onChange={(event) => setConnection({ ...connection, properties: event.target.value })} readOnly={readOnly} /><div className="button-row"><button className="primary" onClick={createConnection} disabled={readOnly || !connection.target}>{t('inspector.create')}</button><button onClick={() => { if (confirmDiscard()) setPendingConnection(null); }}>{t('inspector.cancel')}</button></div></section>}
        {newNodeOpen && <section><NodeEditor value={newNode} onChange={setNewNode} readOnly={readOnly} /></section>}
        {selectedNode && !pendingConnection && !newNodeOpen && <section><NodeEditor value={editNode} onChange={setEditNode} readOnly={readOnly} /><div className="button-row inspector-actions"><button onClick={() => expandNeighbors('both')}>{neighborOffset ? t('inspector.moreNeighbors') : t('inspector.expandNeighbors')}</button><button onClick={connectSelected} disabled={readOnly}>{t('inspector.connect')}</button></div></section>}
        {selectedEdge && !pendingConnection && !newNodeOpen && <section><p className="hint">{selectedEdge.start} → {selectedEdge.end}</p><FieldLabel>{t('inspector.relationshipType')}</FieldLabel><input value={editRelationshipType} onChange={(event) => setEditRelationshipType(event.target.value)} disabled={readOnly} /><p className="hint">{t('inspector.relationshipTypeHelp')}</p><FieldLabel>{t('inspector.properties')}</FieldLabel><textarea value={editRelationship} onChange={(event) => setEditRelationship(event.target.value)} readOnly={readOnly} /></section>}
      </aside>}
      {queryOpen && <QueryPanel open onClose={() => setQueryOpen(false)} onResult={resultHandler} onBeforeResult={confirmDiscard} result={queryResult} history={history} setHistory={setHistory} setMessage={setMessage} resizeLabel={t('layout.resizeQuery')} onResize={(delta) => setQueryHeight((value) => clampSize(value - delta, 180, 720))} readOnly={readOnly} />}
      <div key={status.id} className={`status toast ${status.error ? 'error' : ''} ${status.duration ? '' : 'persistent'}`} style={toastStyle} role="status" aria-live="polite" aria-atomic="true">{status.text}</div>
    </main>
  </div>;
}

createRoot(document.getElementById('root')).render(<I18nProvider><App /></I18nProvider>);
