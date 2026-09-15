import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { createRoot } from 'react-dom/client';
import { I18nProvider, useI18n } from './i18n.js';
import { ArrowDownIcon, ChevronLeftIcon, ChevronRightIcon, GearIcon, MoonIcon, PlusIcon, SearchIcon, SunIcon, SyncIcon, XIcon } from '@primer/octicons-react';
import {
  Background, BackgroundVariant, Controls, Handle, MarkerType, MiniMap, Panel, Position, ReactFlow,
  useEdgesState, useNodesState,
} from '@xyflow/react';
import '@xyflow/react/dist/style.css';
import './styles.css';

const STREAM_CHUNK_SIZE = 500;
const DEFAULT_RELATIONSHIP_LIMIT = 100;
const MAX_RENDER_NODES = 1200;
const MAX_RENDER_RELS = 3000;

async function api(path, options = {}) {
  const response = await fetch(path, { headers: { 'Content-Type': 'application/json', ...(options.headers || {}) }, ...options });
  const body = await response.json().catch(() => ({}));
  if (!response.ok) throw new Error(body.error || response.statusText);
  return body;
}

function nodeTitle(node) {
  const props = node?.properties || {};
  return String(props.name ?? props.title ?? node?.labels?.[0] ?? `Node ${node?.id ?? '?'}`);
}

function mergeGraphs(base, addition) {
  const nodes = new Map(base.nodes.map((node) => [String(node.id), node]));
  const relationships = new Map(base.relationships.map((rel) => [String(rel.id), rel]));
  for (const node of addition.nodes || []) nodes.set(String(node.id), node);
  for (const rel of addition.relationships || []) relationships.set(String(rel.id), rel);
  return { nodes: [...nodes.values()], relationships: [...relationships.values()] };
}

function graphToFlow(graph, positions, selected, visibleTypes, showEdgeLabels, edgeStyle) {
  const displayNodes = graph.nodes.length <= MAX_RENDER_NODES ? graph.nodes : focusedNodes(graph, selected);
  const displayIDs = new Set(displayNodes.map((node) => String(node.id)));
  const displayRelationships = graph.relationships.filter((rel) => displayIDs.has(String(rel.start)) && displayIDs.has(String(rel.end))).slice(0, MAX_RENDER_RELS);
  const connected = new Set();
  if (selected?.kind === 'node') {
    for (const rel of displayRelationships) if (String(rel.start) === selected.id || String(rel.end) === selected.id) connected.add(String(rel.id));
  }
  return {
    nodes: displayNodes.map((node, index) => ({
      id: String(node.id), type: 'graphNode', data: node,
      position: positions[String(node.id)] || { x: 420 + (index % 5) * 180, y: 220 + Math.floor(index / 5) * 150 },
      selected: selected?.kind === 'node' && selected.id === String(node.id),
    })),
    edges: displayRelationships.filter((rel) => !visibleTypes || visibleTypes.includes(rel.type)).map((rel) => ({
      id: String(rel.id), source: String(rel.start), target: String(rel.end), type: edgeStyle, data: rel,
      selected: selected?.kind === 'rel' && selected.id === String(rel.id),
      className: selected && !connected.has(String(rel.id)) && !(selected.kind === 'rel' && selected.id === String(rel.id)) ? 'edge-dimmed' : '',
      label: showEdgeLabels ? rel.type : '',
      labelShowBg: true, labelBgPadding: [5, 3], labelBgBorderRadius: 5,
      markerEnd: { type: MarkerType.ArrowClosed, color: 'var(--edge-arrow)' },
    })),
  };
}

function focusedNodes(graph, selected) {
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
  while (queue.length && chosen.size < MAX_RENDER_NODES) {
    const id = queue.shift();
    if (chosen.has(id)) continue;
    chosen.add(id);
    for (const neighbor of adjacency.get(id) || []) {
      if (!chosen.has(neighbor) && queue.length + chosen.size < MAX_RENDER_NODES) queue.push(neighbor);
    }
  }
  for (const node of graph.nodes) {
    if (chosen.size >= MAX_RENDER_NODES) break;
    chosen.add(String(node.id));
  }
  return graph.nodes.filter((node) => chosen.has(String(node.id)));
}

function SkeletonBlock({ className = '' }) { return <span className={`skeleton-block ${className}`} aria-hidden="true" />; }

function ExploreSkeleton() {
  return <div className="initial-skeleton-sidebar"><SkeletonBlock className="skeleton-title" /><SkeletonBlock className="skeleton-search" /><div className="skeleton-stats"><SkeletonBlock /><SkeletonBlock /></div><SkeletonBlock className="skeleton-heading" />{Array.from({ length: 5 }).map((_, index) => <SkeletonBlock key={index} className="skeleton-row" />)}<SkeletonBlock className="skeleton-heading" />{Array.from({ length: 4 }).map((_, index) => <SkeletonBlock key={index} className="skeleton-row" />)}</div>;
}

function CanvasSkeleton() {
  return <div className="initial-skeleton-canvas"><div className="skeleton-canvas-heading"><SkeletonBlock /><SkeletonBlock /></div><div className="skeleton-canvas-nodes">{Array.from({ length: 6 }).map((_, index) => <SkeletonBlock key={index} />)}</div></div>;
}

function GraphMark() {
  return <svg className="brand-mark" viewBox="0 0 32 32" role="img" aria-label="Graph Editor icon">
    <defs>
      <linearGradient id="graph-mark-gradient" x1="4" y1="4" x2="28" y2="28" gradientUnits="userSpaceOnUse">
        <stop stopColor="#111a32" />
        <stop offset="1" stopColor="#19264a" />
      </linearGradient>
    </defs>
    <rect x="1" y="1" width="30" height="30" rx="8" fill="url(#graph-mark-gradient)" />
    <path d="M25 10A11 11 0 1 0 26 20h-8v-4h9" fill="none" stroke="#f8fafc" strokeWidth="3.2" strokeLinecap="round" strokeLinejoin="round" />
    <path d="M25 10 28.5 7M5 16 1.8 16M15.5 26.5 18 30" fill="none" stroke="#8b5cf6" strokeWidth="1.4" strokeLinecap="round" />
    <circle cx="25" cy="10" r="2.5" fill="#38bdf8" stroke="#0b1220" strokeWidth="1" />
    <circle cx="5" cy="16" r="2.5" fill="#a78bfa" stroke="#0b1220" strokeWidth="1" />
    <circle cx="15.5" cy="26.5" r="2.5" fill="#38bdf8" stroke="#0b1220" strokeWidth="1" />
  </svg>;
}

function GraphNode({ data, selected }) {
  const [hovered, setHovered] = useState(false);
  const label = data.labels?.[0] || 'Node';
  const handlesVisible = hovered || selected;
  const handleClass = handlesVisible ? 'connection-handle handles-visible' : 'connection-handle handles-hidden';
  return <div className={`graph-node ${selected ? 'selected' : ''}`} title={`${nodeTitle(data)}\n${data.labels?.join(', ') || 'No labels'}`} onMouseEnter={() => setHovered(true)} onMouseLeave={() => setHovered(false)}>
    <Handle className={`target-handle ${handleClass}`} type="target" position={Position.Left} id="target" />
    <div className="node-orbit"><span className="node-label">{label}</span><strong>{nodeTitle(data)}</strong><small>#{data.id}</small></div>
    <Handle className={`source-handle ${handleClass}`} type="source" position={Position.Right} id="source" />
  </div>;
}

function ConnectionNodeCard({ node, role, readOnly = false, expanded = false, onToggle }) {
  const { t } = useI18n();
  if (!node) return null;
  return <div className={`connection-node-card ${expanded ? 'expanded' : ''}`}>
    <div className="connection-node-header">
      <div className="connection-node-heading"><span className="connection-node-role">{role}</span><strong>{nodeTitle(node)}</strong><small>{node.labels?.join(' · ') || t('inspector.noLabels')} · #{node.id}</small></div>
      {onToggle && <button type="button" className="icon small lens-button" onClick={onToggle} aria-expanded={expanded} aria-label={expanded ? t('inspector.hideTargetDetails') : t('inspector.inspectTarget')} title={expanded ? t('inspector.hideTargetDetails') : t('inspector.inspectTarget')}><SearchIcon size={16} /></button>}
    </div>
    {readOnly && <span className="connection-readonly">{t('inspector.readOnly')}</span>}
    {expanded && <pre className="connection-node-properties">{JSON.stringify(node.properties || {}, null, 2)}</pre>}
  </div>;
}

function FieldLabel({ children }) { return <label className="field-label">{children}</label>; }

function propertyType(value) {
  if (Array.isArray(value)) return 'array';
  if (value === null) return 'null';
  return typeof value;
}

function castProperty(value, type) {
  if (type === 'number') return Number(value);
  if (type === 'boolean') return value === 'true';
  if (type === 'null') return null;
  if (type === 'array' || type === 'object') { try { return JSON.parse(value); } catch { return value; } }
  return value;
}

function PropertyFields({ text, onChange }) {
  const { t } = useI18n();
  const [advanced, setAdvanced] = useState(false);
  let object = {};
  let valid = true;
  try { object = JSON.parse(text || '{}'); if (!object || Array.isArray(object) || typeof object !== 'object') throw new Error(); } catch { valid = false; }
  const entries = valid ? Object.entries(object) : [];
  const update = (oldKey, patch) => {
    const next = { ...object };
    delete next[oldKey];
    const key = patch.key ?? oldKey;
    next[key] = patch.value === undefined ? object[oldKey] : castProperty(patch.value, patch.type || propertyType(object[oldKey]));
    onChange(JSON.stringify(next, null, 2));
  };
  const add = () => onChange(JSON.stringify({ ...object, new_property: '' }, null, 2));
  return <div className="properties-editor">
    <div className="property-toolbar"><span>{t('nodeEditor.properties')}</span><button type="button" onClick={add}><PlusIcon size={12} />{t('nodeEditor.addField')}</button><button type="button" onClick={() => setAdvanced(!advanced)}>{advanced ? t('nodeEditor.fields') : t('nodeEditor.json')}</button></div>
    {!advanced && valid && entries.map(([key, value]) => <div className="property-row" key={key}>
      <input value={key} aria-label="Property key" onChange={(event) => update(key, { key: event.target.value })} />
      <select value={propertyType(value)} onChange={(event) => update(key, { type: event.target.value, value: String(value) })}>{['string', 'number', 'boolean', 'null', 'array', 'object'].map((type) => <option key={type}>{type}</option>)}</select>
      <input value={value === null ? '' : typeof value === 'object' ? JSON.stringify(value) : String(value)} aria-label="Property value" onChange={(event) => update(key, { value: event.target.value })} />
    </div>)}
    {!valid && !advanced && <div className="invalid-json">{t('nodeEditor.invalidJson')}</div>}
    {advanced && <textarea className="json-editor" value={text} onChange={(event) => onChange(event.target.value)} />}
  </div>;
}

function NodeEditor({ value, onChange, onSubmit, submitLabel }) {
  const { t } = useI18n();
  return <>
    <FieldLabel>{t('nodeEditor.labels')} <small>{t('nodeEditor.labelsHint')}</small></FieldLabel>
    <input value={value.labels} onChange={(event) => onChange({ ...value, labels: event.target.value })} placeholder="Person, Company" />
    <PropertyFields text={value.properties} onChange={(properties) => onChange({ ...value, properties })} />
    <button className="primary full-width" onClick={onSubmit}>{submitLabel}</button>
  </>;
}

function cloneJSON(value) { return JSON.parse(JSON.stringify(value)); }

function ManualPanel({ schema, onSave, setMessage, onClose, onExplore }) {
  const { t } = useI18n();
  const observed = schema?.observed || { labels: [], relationships: [] };
  const manual = schema?.manual || { version: 1, labels: {}, relationships: {} };
  const [labelName, setLabelName] = useState('');
  const [fieldName, setFieldName] = useState('');
  const [newField, setNewField] = useState('');
  const [draft, setDraft] = useState(null);
  const label = observed.labels.find((item) => item.name === labelName);
  const labelDoc = manual.labels?.[labelName] || { fields: {} };
  const observedFields = label?.fields || [];
  const fieldNames = [...new Set([...observedFields.map((field) => field.name), ...Object.keys(labelDoc.fields || {})])].sort();
  const selectedObserved = observedFields.find((field) => field.name === fieldName);

  useEffect(() => {
    if (!observed.labels.some((item) => item.name === labelName)) setLabelName(observed.labels[0]?.name || '');
  }, [observed.labels, labelName]);
  useEffect(() => {
    if (!fieldNames.includes(fieldName)) setFieldName(fieldNames[0] || '');
  }, [fieldNames.join('|'), fieldName]);
  useEffect(() => {
    if (!fieldName) { setDraft(null); return; }
    setDraft({ description: labelDoc.fields?.[fieldName]?.description || '', type: labelDoc.fields?.[fieldName]?.type || selectedObserved?.types?.join(' | ') || '', required: Boolean(labelDoc.fields?.[fieldName]?.required), example: labelDoc.fields?.[fieldName]?.example || selectedObserved?.examples?.[0] || '', notes: labelDoc.fields?.[fieldName]?.notes || '', deprecated: Boolean(labelDoc.fields?.[fieldName]?.deprecated) });
  }, [labelName, fieldName, schema]);

  async function saveField() {
    if (!labelName || !fieldName || !draft) return;
    const next = cloneJSON(manual); next.version = next.version || 1; next.labels ||= {}; next.labels[labelName] ||= { fields: {} }; next.labels[labelName].fields ||= {}; next.labels[labelName].fields[fieldName] = draft;
    try { await onSave(next); setMessage(t('status.manualUpdated', { label: labelName, field: fieldName })); } catch (error) { setMessage(error.message, true); }
  }

  function addField() {
    const nextName = newField.trim();
    if (!nextName || fieldNames.includes(nextName)) return;
    setFieldName(nextName); setNewField(''); setDraft({ description: '', type: '', required: false, example: '', notes: '', deprecated: false });
  }

  return <div className="manual-panel">
    <div className="panel-top"><div><span className="eyebrow">{t('nav.documentation')}</span><h2>{t('nav.manual')}</h2></div><button className="icon small" onClick={onClose} title={t('nav.close')} aria-label={t('nav.close')}><ChevronLeftIcon size={16} /></button></div>
    <div className="sidebar-tabs"><button onClick={onExplore}>{t('nav.explore')}</button><button className="active">{t('nav.manual')}</button></div>
    <p className="panel-note">{t('manual.description')}</p>
    <FieldLabel>{t('manual.label')}</FieldLabel>
    <select value={labelName} onChange={(event) => { setLabelName(event.target.value); setFieldName(''); }}><option value="">{t('manual.chooseLabel')}</option>{observed.labels.map((item) => <option key={item.name} value={item.name}>{item.name} · {item.count}</option>)}</select>
    {label && <>
      <div className="manual-entity-heading"><div><strong>{label.name}</strong><small>{label.count} {t('manual.observedNodes')}</small></div><span>{fieldNames.length} {t('manual.fields')}</span></div>
      <div className="manual-fields">{fieldNames.map((name) => { const field = observedFields.find((item) => item.name === name); const optional = field ? field.present < field.total : !labelDoc.fields?.[name]?.required; return <button key={name} className={fieldName === name ? 'manual-field active' : 'manual-field'} onClick={() => setFieldName(name)}><span><strong>{name}{optional ? '?' : ''}</strong><small>{field ? `${field.present}/${field.total}` : t('manual.documented')}</small></span><em>{field?.types?.join(' | ') || labelDoc.fields?.[name]?.type || 'type?'}</em></button>; })}</div>
      <div className="manual-add"><input value={newField} onChange={(event) => setNewField(event.target.value)} placeholder={t('manual.newField')} /><button onClick={addField}>{t('manual.add')}</button></div>
      {draft && <section className="manual-editor"><div className="manual-editor-heading"><strong>{fieldName}{selectedObserved && selectedObserved.present < selectedObserved.total ? '?' : ''}</strong><small>{selectedObserved ? t('manual.present', { present: selectedObserved.present, total: selectedObserved.total }) : t('manual.documented')}</small></div><FieldLabel>{t('manual.descriptionLabel')}</FieldLabel><input value={draft.description} onChange={(event) => setDraft({ ...draft, description: event.target.value })} placeholder={t('manual.descriptionPlaceholder')} /><FieldLabel>{t('manual.expectedType')}</FieldLabel><input value={draft.type} onChange={(event) => setDraft({ ...draft, type: event.target.value })} placeholder={t('manual.typePlaceholder')} /><FieldLabel>{t('manual.example')}</FieldLabel><input value={draft.example} onChange={(event) => setDraft({ ...draft, example: event.target.value })} placeholder={t('manual.examplePlaceholder')} /><FieldLabel>{t('manual.notes')}</FieldLabel><textarea value={draft.notes} onChange={(event) => setDraft({ ...draft, notes: event.target.value })} placeholder={t('manual.notesPlaceholder')} /><label className="manual-check"><input type="checkbox" checked={draft.required} onChange={(event) => setDraft({ ...draft, required: event.target.checked })} /> {t('manual.required')}</label><label className="manual-check"><input type="checkbox" checked={draft.deprecated} onChange={(event) => setDraft({ ...draft, deprecated: event.target.checked })} /> {t('manual.deprecated')}</label><button className="primary full-width" onClick={saveField}>{t('manual.saveField')}</button></section>}
      <div className="schema-heading"><span>{t('manual.relationships')}</span></div><div className="schema-list type-list">{observed.relationships.map((item) => <span className="type-chip" key={item.name}>{item.name}<small>{item.count}</small></span>)}</div>
    </>}
  </div>;
}

function SettingsPanel({ types, visibleTypes, setVisibleTypes, showEdgeLabels, setShowEdgeLabels, edgeStyle, setEdgeStyle, onClose }) {
  const { t } = useI18n();
  const allTypes = types.map((item) => item.name);
  const activeTypes = visibleTypes || allTypes;
  const toggleType = (type) => setVisibleTypes(activeTypes.includes(type) ? activeTypes.filter((item) => item !== type) : [...activeTypes, type]);
  const edgeStyles = [['default', t('settings.curved')], ['straight', t('settings.straight')], ['smoothstep', t('settings.smoothStep')], ['step', t('settings.step')], ['simplebezier', t('settings.simpleBezier')]];
  return <aside className="settings-panel">
    <div className="panel-top"><div><span className="eyebrow">UI</span><h2>{t('settings.title')}</h2></div><button className="icon small" onClick={onClose} title={t('nav.close')} aria-label={t('nav.close')}><XIcon size={16} /></button></div>
    <p className="panel-note">{t('settings.help')}</p>
    <div className="settings-section"><div className="settings-heading"><span>{t('settings.relationshipTypes')}</span><div className="button-row compact"><button onClick={() => setVisibleTypes(null)}>{t('settings.allTypes')}</button><button onClick={() => setVisibleTypes([])}>{t('settings.noneTypes')}</button></div></div><div className="settings-type-list">{types.length === 0 && <span className="hint">{t('settings.noneTypes')}</span>}{types.map((item) => <label className="settings-check" key={item.name}><input type="checkbox" checked={activeTypes.includes(item.name)} onChange={() => toggleType(item.name)} /><span>{item.name}</span><small>{item.count}</small></label>)}</div></div>
    <div className="settings-section"><label className="settings-check"><input type="checkbox" checked={showEdgeLabels} onChange={(event) => setShowEdgeLabels(event.target.checked)} /><span>{t('settings.showLabels')}</span></label></div>
    <div className="settings-section"><div className="settings-heading"><span>{t('settings.edgeStyle')}</span></div><div className="edge-style-grid">{edgeStyles.map(([value, label]) => <button type="button" key={value} className={`edge-style-option ${edgeStyle === value ? 'active' : ''}`} onClick={() => setEdgeStyle(value)} aria-pressed={edgeStyle === value}><EdgeStyleIcon style={value} /><strong>{label}</strong></button>)}</div></div>
  </aside>;
}

function EdgeStyleIcon({ style }) {
  const paths = {
    default: 'M4 20 C 14 20, 24 4, 36 4',
    straight: 'M4 20 L36 4',
    smoothstep: 'M4 20 H13 Q18 20 18 15 V9 Q18 4 23 4 H36',
    step: 'M4 20 H19 V4 H36',
    simplebezier: 'M4 20 C 12 8, 28 16, 36 4',
  };
  return <svg className="edge-style-icon" viewBox="0 0 40 24" aria-hidden="true"><path d={paths[style] || paths.default} /></svg>;
}

function GraphTable({ result }) {
  if (!result) return null;
  return <div className="result-table-wrap"><table><thead><tr>{result.columns.map((column) => <th key={column}>{column}</th>)}</tr></thead><tbody>{result.rows.map((row, rowIndex) => <tr key={rowIndex}>{result.columns.map((_column, columnIndex) => <td key={columnIndex}>{formatValue(row[columnIndex])}</td>)}</tr>)}</tbody></table></div>;
}

function formatValue(value) {
  if (value === null || value === undefined) return 'null';
  if (typeof value === 'object') return JSON.stringify(value);
  return String(value);
}

function NodeTable({ filter, onSelect }) {
  const { t } = useI18n();
  const [items, setItems] = useState([]);
  const [page, setPage] = useState(0);
  const [pageSize, setPageSize] = useState(50);
  const [hasMore, setHasMore] = useState(false);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState('');

  useEffect(() => {
    let active = true;
    setLoading(true);
    setError('');
    const params = new URLSearchParams({ q: filter.q, offset: String(page * pageSize), limit: String(pageSize) });
    for (const label of filter.labels) params.append('label', label);
    api(`/api/explore?${params}`).then((response) => {
      if (!active) return;
      setItems(response.graph.nodes || []);
      setHasMore(response.hasMore);
    }).catch((cause) => { if (active) setError(cause.message); }).finally(() => { if (active) setLoading(false); });
    return () => { active = false; };
  }, [filter.q, filter.labels.join('|'), page, pageSize]);

  useEffect(() => setPage(0), [filter.q, filter.labels.join('|')]);

  return <section className="node-table-view">
    <div className="table-first-heading"><div><span className="eyebrow">{t('explore.tableEyebrow')}</span><h2>{t('explore.selectNode')}</h2></div><span className="table-count">{t('explore.tableCount', { count: items.length })}</span></div>
    <p className="panel-note">{t('explore.tableHelp')}</p>
    {loading && <div className="node-table-wrap skeleton-table" aria-label={t('explore.loading')}>{Array.from({ length: 10 }).map((_, index) => <div className="skeleton-table-row" key={index}><SkeletonBlock /><SkeletonBlock /><SkeletonBlock /><SkeletonBlock /></div>)}</div>}
    {error && <div className="table-error">{error}</div>}
    {!loading && !error && <div className="node-table-wrap"><table className="node-table"><thead><tr><th>{t('explore.id')}</th><th>{t('explore.labels')}</th><th>{t('explore.name')}</th><th>{t('explore.properties')}</th></tr></thead><tbody>{items.map((node) => <tr key={node.id} tabIndex="0" onClick={() => onSelect(node)} onKeyDown={(event) => { if (event.key === 'Enter' || event.key === ' ') { event.preventDefault(); onSelect(node); } }}><td>#{node.id}</td><td>{node.labels?.join(' · ') || '—'}</td><td>{nodeTitle(node)}</td><td>{Object.keys(node.properties || {}).length}</td></tr>)}</tbody></table>{!items.length && <div className="table-empty">{t('explore.noNodes')}</div>}</div>}
    <div className="table-pagination"><label>{t('explore.pageSize')} <select value={pageSize} onChange={(event) => { setPageSize(Number(event.target.value)); setPage(0); }}>{[25, 50, 100, 250].map((size) => <option key={size} value={size}>{size}</option>)}</select></label><button disabled={page === 0 || loading} onClick={() => setPage((value) => value - 1)}>{t('explore.previous')}</button><span>{t('explore.page', { page: page + 1 })}</span><button disabled={!hasMore || loading} onClick={() => setPage((value) => value + 1)}>{t('explore.next')}</button></div>
  </section>;
}

function QueryPanel({ open, onClose, onResult, result, history, setHistory, setMessage, onResize, resizeLabel }) {
  const { t } = useI18n();
  const [query, setQuery] = useState('MATCH (n)-[r]->(m) RETURN n, r, m LIMIT 50');
  const [params, setParams] = useState('{}');
  const [running, setRunning] = useState(false);
  const [view, setView] = useState('graph');
  const abortRef = useRef(null);
  if (!open) return null;
  async function run() {
    let parsed;
    try { parsed = JSON.parse(params || '{}'); } catch { setMessage('Parameters must be valid JSON.', true); return; }
    abortRef.current = new AbortController(); setRunning(true); setMessage(t('status.queryRunning'), false, true);
    try {
      const response = await api('/api/query', { method: 'POST', signal: abortRef.current.signal, body: JSON.stringify({ query, params: parsed }) });
      onResult(response); setView(response.graph.nodes.length || response.graph.relationships.length ? 'graph' : 'table');
      setHistory((items) => [{ query, params }, ...items.filter((item) => item.query !== query)].slice(0, 20));
      setMessage(response.truncated ? t('status.queryCompleteTruncated') : t('status.queryComplete'));
    } catch (error) { if (error.name !== 'AbortError') setMessage(error.message, true); }
    finally { setRunning(false); abortRef.current = null; }
  }
  return <section className="query-panel">
    <ResizeHandle side="query" axis="y" label={resizeLabel} onResize={onResize} />
    <div className="query-heading"><div><span className="eyebrow">{t('query.workbench')}</span><h2>{t('query.title')}</h2></div><div className="button-row compact"><button onClick={onClose}>{t('query.close')}</button>{running ? <button onClick={() => abortRef.current?.abort()}>{t('query.cancel')}</button> : <button className="primary" onClick={run}>{t('query.run')} <kbd>Ctrl↵</kbd></button>}</div></div>
    <textarea className="cypher-editor" value={query} onChange={(event) => setQuery(event.target.value)} onKeyDown={(event) => { if ((event.ctrlKey || event.metaKey) && event.key === 'Enter') { event.preventDefault(); run(); } }} spellCheck="false" />
    <div className="query-options"><input value={params} onChange={(event) => setParams(event.target.value)} aria-label={t('query.parameters')} placeholder='Parameters JSON, e.g. {"id": 1}' /><span>{t('query.readsWrites')}</span></div>
    {history.length > 0 && <details><summary>{t('query.history', { count: history.length })}</summary><div className="history-list">{history.map((item, index) => <button key={index} onClick={() => { setQuery(item.query); setParams(JSON.stringify(item.params, null, 2)); }}>{item.query.split('\n')[0].slice(0, 72)}</button>)}</div></details>}
    {result && <div className="query-result"><div className="result-toolbar"><span>{t('query.rows', { count: result.rows.length })}{result.truncated ? ` · ${t('query.truncated')}` : ''}</span><div className="button-row compact"><button className={view === 'graph' ? 'active' : ''} onClick={() => setView('graph')}>{t('query.graph')}</button><button className={view === 'table' ? 'active' : ''} onClick={() => setView('table')}>{t('query.table')}</button></div></div>{view === 'table' ? <GraphTable result={result} /> : <div className="result-summary">{t('query.resultSummary', { nodes: result.graph.nodes.length, relationships: result.graph.relationships.length })}</div>}</div>}
  </section>;
}

function readStoredSize(key, fallback) {
  if (typeof localStorage === 'undefined') return fallback;
  const value = Number(localStorage.getItem(key));
  return Number.isFinite(value) && value > 0 ? value : fallback;
}

function clampSize(value, minimum, maximum) {
  return Math.max(minimum, Math.min(maximum, value));
}

function ResizeHandle({ side, axis, label, onResize }) {
  const onPointerDown = (event) => {
    if (event.button !== 0) return;
    event.preventDefault();
    event.stopPropagation();
    const start = axis === 'x' ? event.clientX : event.clientY;
    let previous = start;
    const resizingClass = axis === 'x' ? 'resizing-x' : 'resizing-y';
    document.body.classList.add(resizingClass);
    const onPointerMove = (moveEvent) => {
      const current = axis === 'x' ? moveEvent.clientX : moveEvent.clientY;
      onResize(current - previous);
      previous = current;
    };
    const onPointerUp = () => {
      window.removeEventListener('pointermove', onPointerMove);
      window.removeEventListener('pointerup', onPointerUp);
      window.removeEventListener('pointercancel', onPointerUp);
      document.body.classList.remove(resizingClass);
    };
    window.addEventListener('pointermove', onPointerMove);
    window.addEventListener('pointerup', onPointerUp);
    window.addEventListener('pointercancel', onPointerUp);
  };
  const onKeyDown = (event) => {
    const amount = axis === 'x'
      ? (event.key === 'ArrowRight' ? 16 : event.key === 'ArrowLeft' ? -16 : 0)
      : (event.key === 'ArrowDown' ? 16 : event.key === 'ArrowUp' ? -16 : 0);
    if (!amount) return;
    event.preventDefault();
    onResize(amount);
  };
  return <div className={`resize-handle ${side}`} role="separator" aria-label={label} aria-orientation={axis === 'x' ? 'vertical' : 'horizontal'} tabIndex="0" onPointerDown={onPointerDown} onKeyDown={onKeyDown} />;
}

function App() {
  const { t, locale, setLocale } = useI18n();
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
  const [status, setStatus] = useState({ text: '', error: false });
  const statusTimerRef = useRef(null);
  const [overview, setOverview] = useState({ nodes: 0, relationships: 0, labels: [], types: [], readOnly: false });
  const [schema, setSchema] = useState({ observed: { labels: [], relationships: [] }, manual: { version: 1, labels: {}, relationships: {} } });
  const [leftOpen, setLeftOpen] = useState(true);
  const [leftMode, setLeftMode] = useState('explore');
  const [settingsOpen, setSettingsOpen] = useState(false);
  const [visibleTypes, setVisibleTypes] = useState(null);
  const [showEdgeLabels, setShowEdgeLabels] = useState(false);
  const [edgeStyle, setEdgeStyle] = useState(() => (typeof localStorage !== 'undefined' && localStorage.getItem('grafqlite.edgeStyle')) || 'smoothstep');
  const [theme, setTheme] = useState(() => (typeof localStorage !== 'undefined' && localStorage.getItem('grafqlite.theme')) || 'dark-purple');
  const [queryOpen, setQueryOpen] = useState(false);
  const [history, setHistory] = useState([]);
  const [queryResult, setQueryResult] = useState(null);
  const [newNodeOpen, setNewNodeOpen] = useState(false);
  const [newNode, setNewNode] = useState({ labels: '', properties: '{}' });
  const [editNode, setEditNode] = useState({ labels: '', properties: '{}' });
  const [editRelationship, setEditRelationship] = useState('{}');
  const [connection, setConnection] = useState({ type: 'RELATED_TO', properties: '{}', target: '' });
  const [filter, setFilter] = useState({ labels: [], q: '', offset: 0 });
  const [sampleInfo, setSampleInfo] = useState({ hasMore: false, offset: 0 });
  const [tableViewOpen, setTableViewOpen] = useState(true);
  const [initialLoading, setInitialLoading] = useState(true);
  const [neighborOffset, setNeighborOffset] = useState(0);
  const [dataChanged, setDataChanged] = useState(false);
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
    setStatus({ text, error });
    if (text && !persist) {
      statusTimerRef.current = setTimeout(() => {
        setStatus({ text: '', error: false });
        statusTimerRef.current = null;
      }, error ? 6000 : 3600);
    }
  }, []);
  useEffect(() => () => {
    if (statusTimerRef.current) clearTimeout(statusTimerRef.current);
  }, []);
  const selectedNode = selected?.kind === 'node' ? graph.nodes.find((node) => String(node.id) === selected.id) : null;
  const selectedEdge = selected?.kind === 'rel' ? graph.relationships.find((rel) => String(rel.id) === selected.id) : null;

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
  const loadSample = useCallback(async (nextFilter = filter, replace = true) => { streamRunRef.current += 1; const params = new URLSearchParams({ q: nextFilter.q, offset: String(nextFilter.offset), limit: '50' }); for (const label of nextFilter.labels) params.append('label', label); const response = await api(`/api/explore?${params}`); applyGraph(response.graph, { merge: !replace }); setSampleInfo({ hasMore: response.hasMore, offset: response.offset }); }, [applyGraph, filter]);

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
    if (currentOverview.relationships > DEFAULT_RELATIONSHIP_LIMIT) {
      const run = ++streamRunRef.current;
      setTableViewOpen(true);
      setSelected(null);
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
  useEffect(() => { if (selectedNode) setEditNode({ labels: selectedNode.labels.join(', '), properties: JSON.stringify(selectedNode.properties || {}, null, 2) }); if (selectedEdge) setEditRelationship(JSON.stringify(selectedEdge.properties || {}, null, 2)); }, [selectedNode, selectedEdge]);
  useEffect(() => { setNeighborOffset(0); }, [selected?.id]);
  useEffect(() => { requestAnimationFrame(() => flowApi.current?.fitView({ padding: .2, duration: 180 })); }, [leftOpen]);

  const nodeTypes = useMemo(() => ({ graphNode: GraphNode }), []);
  const largeDataset = overview.relationships > DEFAULT_RELATIONSHIP_LIMIT;
  const refresh = async () => { try { if (filter.labels.length || filter.q) { await Promise.all([loadOverview(), loadSchema()]); await loadSample({ ...filter, offset: 0 }); } else await loadDefaultGraph(); setFilter((value) => ({ ...value, offset: 0 })); setDataChanged(false); setMessage(t('status.viewRefreshed')); } catch (error) { setMessage(error.message, true); } };
  const saveManual = async (manual) => { const saved = await api('/api/manual', { method: 'PUT', body: JSON.stringify(manual) }); setSchema((current) => ({ ...current, manual: saved })); };
  const onConnect = useCallback((params) => { if (!params.source || !params.target) return; setPendingConnection({ start: String(params.source), end: String(params.target) }); setConnection({ type: 'RELATED_TO', properties: '{}', target: String(params.target) }); setSourceDetailsOpen(false); setTargetDetailsOpen(false); }, []);
  const onNodeClick = useCallback((_event, node) => { setSettingsOpen(false); setSelected({ kind: 'node', id: String(node.id) }); }, []);
  const onEdgeClick = useCallback((_event, edge) => { setSettingsOpen(false); setSelected({ kind: 'rel', id: String(edge.id) }); }, []);
  const onPaneClick = useCallback(() => setSelected(null), []);
  const onNodeDragStop = useCallback((_event, node) => { const next = { ...positionsRef.current, [node.id]: node.position }; positionsRef.current = next; setPositions(next); }, []);

  async function addNode() { try { const labels = newNode.labels.split(',').map((value) => value.trim()).filter(Boolean); const properties = JSON.parse(newNode.properties || '{}'); const response = await api('/api/nodes', { method: 'POST', body: JSON.stringify({ labels, properties }) }); applyGraph(mergeGraphs(graph, { nodes: [{ id: response.id, labels, properties }], relationships: [] })); setNewNode({ labels: '', properties: '{}' }); setNewNodeOpen(false); await Promise.all([loadOverview(), loadSchema()]); setMessage(t('status.nodeAdded')); } catch (error) { setMessage(error.message, true); } }
  async function saveNode() { if (!selectedNode) return; try { const labels = editNode.labels.split(',').map((value) => value.trim()).filter(Boolean); const properties = JSON.parse(editNode.properties || '{}'); await api(`/api/nodes/${selectedNode.id}`, { method: 'PATCH', body: JSON.stringify({ labels, properties }) }); applyGraph({ nodes: graph.nodes.map((node) => node.id === selectedNode.id ? { ...node, labels, properties } : node), relationships: graph.relationships }); setMessage(t('status.nodeSaved')); await Promise.all([loadOverview(), loadSchema()]); } catch (error) { setMessage(error.message, true); } }
  async function removeNode() { if (!selectedNode || !window.confirm(t('confirm.removeNode', { id: selectedNode.id }))) return; try { await api(`/api/nodes/${selectedNode.id}`, { method: 'DELETE' }); setSelected(null); applyGraph({ nodes: graph.nodes.filter((node) => String(node.id) !== selectedNode.id), relationships: graph.relationships.filter((rel) => String(rel.start) !== selectedNode.id && String(rel.end) !== selectedNode.id) }); await Promise.all([loadOverview(), loadSchema()]); setMessage(t('status.nodeRemoved')); } catch (error) { setMessage(error.message, true); } }
  async function createConnection() { if (!pendingConnection) return; try { const type = connection.type.trim() || 'RELATED_TO'; const properties = JSON.parse(connection.properties || '{}'); const response = await api('/api/relationships', { method: 'POST', body: JSON.stringify({ start: pendingConnection.start, end: pendingConnection.end, type, properties }) }); applyGraph({ nodes: graph.nodes, relationships: [...graph.relationships, { id: response.id, start: pendingConnection.start, end: pendingConnection.end, type, properties }] }); setPendingConnection(null); setMessage(t('status.relationshipCreated')); await Promise.all([loadOverview(), loadSchema()]); } catch (error) { setMessage(error.message, true); } }
  async function saveRelationship() { if (!selectedEdge) return; try { const properties = JSON.parse(editRelationship || '{}'); await api(`/api/relationships/${selectedEdge.id}`, { method: 'PATCH', body: JSON.stringify({ properties }) }); applyGraph({ nodes: graph.nodes, relationships: graph.relationships.map((rel) => rel.id === selectedEdge.id ? { ...rel, properties } : rel) }); await loadSchema(); setMessage(t('status.relationshipSaved')); } catch (error) { setMessage(error.message, true); } }
  async function removeRelationship() { if (!selectedEdge || !window.confirm(t('confirm.removeRelationship', { type: selectedEdge.type }))) return; try { await api(`/api/relationships/${selectedEdge.id}`, { method: 'DELETE' }); setSelected(null); applyGraph({ nodes: graph.nodes, relationships: graph.relationships.filter((rel) => String(rel.id) !== selectedEdge.id) }); await Promise.all([loadOverview(), loadSchema()]); setMessage(t('status.relationshipRemoved')); } catch (error) { setMessage(error.message, true); } }
  async function expandNeighbors(direction = 'both') { if (!selectedNode) return; try { const response = await api(`/api/neighbors?id=${selectedNode.id}&direction=${direction}&offset=${neighborOffset}&limit=50`); applyGraph(response.graph, { merge: true }); setNeighborOffset(response.hasMore ? neighborOffset + 50 : 0); setMessage(response.hasMore ? t('status.neighborsRemain') : t('status.neighborsExpanded')); } catch (error) { setMessage(error.message, true); } }
  async function inspectTableNode(node) { try { streamRunRef.current += 1; const response = await api(`/api/neighbors?id=${node.id}&direction=both&offset=0&limit=50`); applyGraph(response.graph, { layout: true }); setTableViewOpen(false); setSelected({ kind: 'node', id: String(node.id) }); setMessage(t('status.neighborhoodLoaded')); } catch (error) { setMessage(error.message, true); } }
  function connectSelected() { if (selectedNode) { setPendingConnection({ start: String(selectedNode.id), end: String(selectedNode.id) }); setConnection({ type: 'RELATED_TO', properties: '{}', target: String(selectedNode.id) }); setSourceDetailsOpen(false); setTargetDetailsOpen(false); } }
  const deleteSelected = useCallback(() => { if (selected?.kind === 'node') removeNode(); if (selected?.kind === 'rel') removeRelationship(); }, [selected, selectedNode, selectedEdge]);
  useEffect(() => { if (typeof localStorage !== 'undefined') localStorage.setItem('grafqlite.theme', theme); }, [theme]);
  useEffect(() => { if (typeof localStorage !== 'undefined') localStorage.setItem('grafqlite.edgeStyle', edgeStyle); }, [edgeStyle]);
  useEffect(() => { if (typeof localStorage !== 'undefined') localStorage.setItem('grafqlite.leftWidth', String(leftWidth)); }, [leftWidth]);
  useEffect(() => { if (typeof localStorage !== 'undefined') localStorage.setItem('grafqlite.rightWidth', String(rightWidth)); }, [rightWidth]);
  useEffect(() => { if (typeof localStorage !== 'undefined') localStorage.setItem('grafqlite.queryHeight', String(queryHeight)); }, [queryHeight]);
  useEffect(() => { const onKeyDown = (event) => { if ((event.key === 'Delete' || event.key === 'Backspace') && !['INPUT', 'TEXTAREA', 'SELECT'].includes(document.activeElement?.tagName)) deleteSelected(); if (event.key === 'Escape') { setPendingConnection(null); setQueryOpen(false); setSettingsOpen(false); } }; window.addEventListener('keydown', onKeyDown); return () => window.removeEventListener('keydown', onKeyDown); }, [deleteSelected]);

  const selectLabel = async (label, event) => { const labels = event?.shiftKey ? (filter.labels.includes(label) ? filter.labels.filter((item) => item !== label) : [...filter.labels, label]) : [label]; const next = { labels, q: '', offset: 0 }; setFilter(next); if (largeDataset) return; try { await loadSample(next); } catch (error) { setMessage(error.message, true); } };
  const submitSearch = async (event) => { event.preventDefault(); const next = { ...filter, offset: 0 }; setFilter(next); if (largeDataset) return; try { await loadSample(next); } catch (error) { setMessage(error.message, true); } };
  const resultHandler = (result) => { setQueryResult(result); if (result.graph.nodes.length || result.graph.relationships.length) applyGraph(result.graph); setDataChanged(Boolean(result.mutated)); if (result.mutated) Promise.all([loadOverview(), loadSchema()]).catch((error) => setMessage(error.message, true)); };
  const pendingStartNode = pendingConnection && graph.nodes.find((node) => String(node.id) === pendingConnection.start);
  const pendingTargetNode = pendingConnection && graph.nodes.find((node) => String(node.id) === String(connection.target || pendingConnection.end));
  const panelTitle = pendingConnection ? t('inspector.createRelationship') : newNodeOpen ? t('inspector.newNode') : selectedNode ? t('inspector.node', { id: selectedNode.id }) : selectedEdge ? t('inspector.relationship', { type: selectedEdge.type, id: selectedEdge.id }) : '';
  return <div className={`app theme-${theme}`}>
    <header className="app-header"><div className="brand"><GraphMark /><h1>Graph Editor</h1></div><label className="locale-picker"><span className="sr-only">{t('locale.label')}</span><select value={locale} onChange={(event) => setLocale(event.target.value)} aria-label={t('locale.label')}><option value="en">🇬🇧 English</option><option value="it">🇮🇹 Italiano</option></select></label><span className="subtitle">{t('app.subtitle')}</span><div className="header-actions">{dataChanged && <span className="stale-badge">{t('app.databaseChanged')}</span>}<button className="icon theme-toggle" onClick={() => setTheme(theme === 'light' ? 'dark-purple' : 'light')} title={theme === 'light' ? t('settings.switchToDark') : t('settings.switchToLight')} aria-label={theme === 'light' ? t('settings.switchToDark') : t('settings.switchToLight')}>{theme === 'light' ? <MoonIcon size={16} /> : <SunIcon size={16} />}</button><button className="icon" onClick={() => setSettingsOpen(!settingsOpen)} title={t('settings.title')} aria-label={t('settings.title')}><GearIcon size={16} /></button><button className="icon" onClick={refresh} title={t('app.refresh')} aria-label={t('app.refresh')}><SyncIcon size={16} /></button></div></header>
    <main className={`workspace ${leftOpen ? '' : 'left-collapsed'} ${queryOpen ? 'query-open' : ''}`} style={{ '--left-width': `${leftWidth}px`, '--right-width': `${rightWidth}px`, '--query-height': `${queryHeight}px` }}>
      {initialLoading && <div className="initial-loading-overlay"><ExploreSkeleton /><CanvasSkeleton /></div>}
      {leftOpen && leftMode === 'explore' && <aside className="schema-panel"><div className="panel-top"><div><span className="eyebrow">{t('nav.database')}</span><h2>{t('nav.explore')}</h2></div><button className="icon small" onClick={() => setLeftOpen(false)} title={t('nav.close')} aria-label={t('nav.close')}><ChevronLeftIcon size={16} /></button></div><div className="sidebar-tabs"><button className="active" onClick={() => setLeftMode('explore')}>{t('nav.explore')}</button><button onClick={() => setLeftMode('manual')}>{t('nav.manual')}</button></div><form className="search-form" onSubmit={submitSearch}><input value={filter.q} onChange={(event) => setFilter({ ...filter, q: event.target.value })} placeholder={t('explore.searchPlaceholder')} /><button className="primary" type="submit">{t('explore.search')}</button></form><div className="db-stats"><div><strong>{overview.nodes}</strong><span>{t('explore.nodes')}</span></div><div><strong>{overview.relationships}</strong><span>{t('explore.relationships')}</span></div></div><div className="schema-heading"><span>{t('explore.labels')}</span><button onClick={() => { const next = { labels: [], q: '', offset: 0 }; setFilter(next); loadSample(next).catch((error) => setMessage(error.message, true)); }}>{t('explore.all')}</button></div><div className="schema-list">{overview.labels.map((item) => <button className={filter.labels.includes(item.name) ? 'schema-item active' : 'schema-item'} key={item.name} onClick={(event) => selectLabel(item.name, event)} title={t('explore.labelHelp')}><span className="schema-dot" />{item.name}<small>{item.count}</small></button>)}</div><div className="schema-heading"><span>{t('explore.relationshipTypes')}</span></div><div className="schema-list type-list">{overview.types.map((item) => <span className="type-chip" key={item.name}>{item.name}<small>{item.count}</small></span>)}</div><div className="sample-nav">{(sampleInfo.hasMore || filter.offset > 0) && <button disabled={filter.offset === 0} onClick={() => { const next = { ...filter, offset: Math.max(0, filter.offset - 50) }; setFilter(next); loadSample(next).catch((error) => setMessage(error.message, true)); }}>{t('explore.previous')}</button>}<span>{filter.offset + 1}–{filter.offset + 50}</span>{sampleInfo.hasMore && <button onClick={() => { const next = { ...filter, offset: filter.offset + 50 }; setFilter(next); loadSample(next).catch((error) => setMessage(error.message, true)); }}>{t('explore.next')}</button>}</div><p className="panel-note">{t('explore.help')}</p></aside>}
      {leftOpen && leftMode === 'manual' && <aside className="schema-panel manual-sidebar"><ManualPanel schema={schema} onSave={saveManual} setMessage={setMessage} onClose={() => setLeftOpen(false)} onExplore={() => setLeftMode('explore')} /></aside>}
      {!leftOpen && <button className="open-left" onClick={() => setLeftOpen(true)}><ChevronRightIcon size={16} /> {t('nav.explore')}</button>}
      <section className="canvas-wrap">{leftOpen && <ResizeHandle side="left" axis="x" label={t('layout.resizeSidebar')} onResize={(delta) => setLeftWidth((value) => clampSize(value + delta, 220, 440))} />}{(settingsOpen || pendingConnection || newNodeOpen || selectedNode || selectedEdge) && <ResizeHandle side="right" axis="x" label={t('layout.resizeInspector')} onResize={(delta) => setRightWidth((value) => clampSize(value - delta, 280, 500))} />}{largeDataset && tableViewOpen && !settingsOpen && !newNodeOpen && !pendingConnection ? <NodeTable filter={filter} onSelect={inspectTableNode} /> : <ReactFlow nodes={nodes} edges={edges} nodeTypes={nodeTypes} onInit={(instance) => { flowApi.current = instance; }} onNodesChange={onNodesChange} onEdgesChange={onEdgesChange} onConnect={onConnect} onNodeClick={onNodeClick} onEdgeClick={onEdgeClick} onPaneClick={onPaneClick} onNodeDragStop={onNodeDragStop} fitView fitViewOptions={{ padding: .2 }} deleteKeyCode={null} nodesConnectable nodesDraggable selectionOnDrag={false} snapToGrid snapGrid={[16, 16]} minZoom={.15} maxZoom={2.5} defaultEdgeOptions={{ type: 'smoothstep', markerEnd: { type: MarkerType.ArrowClosed } }}><Background variant={BackgroundVariant.Dots} gap={28} size={1.4} color="var(--canvas-grid)" /><Controls showInteractive={false} /><MiniMap nodeColor={(node) => node.selected ? 'var(--accent-bright)' : 'var(--minimap-node)'} maskColor="#080b1099" pannable zoomable /><Panel position="top-left" className="canvas-toolbar">{largeDataset && !tableViewOpen && <button onClick={() => { setSelected(null); setTableViewOpen(true); }}>{t('toolbar.backToTable')}</button>}<button onClick={() => setNewNodeOpen(true)}><PlusIcon size={14} />{t('toolbar.node')}</button><button onClick={() => layoutGraph(graph, true)}>{t('toolbar.rearrange')}</button><button className={queryOpen ? 'active' : ''} onClick={() => setQueryOpen(!queryOpen)}>{t('toolbar.query')}</button></Panel><Panel position="top-right" className="canvas-legend"><span className="legend-title">{t('canvas.legendTitle')}</span><span><i className="legend-dot output" />{t('canvas.output')}</span><span><i className="legend-dot input" />{t('canvas.input')}</span><span className="legend-help">{t('canvas.dragBody')}</span><span className="legend-help">{t('canvas.dragRelationship')}</span></Panel></ReactFlow>}</section>
      {settingsOpen && <SettingsPanel types={overview.types} visibleTypes={visibleTypes} setVisibleTypes={setVisibleTypes} showEdgeLabels={showEdgeLabels} setShowEdgeLabels={setShowEdgeLabels} edgeStyle={edgeStyle} setEdgeStyle={setEdgeStyle} onClose={() => setSettingsOpen(false)} />}
      {!settingsOpen && (pendingConnection || newNodeOpen || selectedNode || selectedEdge) && <aside className="inspector"><div className="panel-top"><div><span className="eyebrow">{t('inspector.title')}</span><h2>{panelTitle}</h2></div><button className="icon small" onClick={() => { setSelected(null); setPendingConnection(null); setNewNodeOpen(false); }} title={t('nav.close')} aria-label={t('nav.close')}><XIcon size={16} /></button></div>
        {pendingConnection && <section className="connection-editor"><div className="connection-endpoints"><ConnectionNodeCard node={pendingStartNode} role={t('inspector.source')} readOnly expanded={sourceDetailsOpen} onToggle={() => setSourceDetailsOpen((value) => !value)} /><div className="connection-direction" aria-hidden="true"><ArrowDownIcon size={16} /></div><ConnectionNodeCard node={pendingTargetNode} role={t('inspector.target')} expanded={targetDetailsOpen} onToggle={() => setTargetDetailsOpen((value) => !value)} /></div><FieldLabel>{t('inspector.target')}</FieldLabel><select value={connection.target} onChange={(event) => { setConnection({ ...connection, target: event.target.value }); setPendingConnection({ ...pendingConnection, end: event.target.value }); }}><option value="">{t('inspector.chooseNode')}</option>{graph.nodes.map((node) => <option key={node.id} value={node.id}>{nodeTitle(node)} · #{node.id}</option>)}</select><FieldLabel>{t('inspector.relationshipType')}</FieldLabel><input value={connection.type} onChange={(event) => setConnection({ ...connection, type: event.target.value })} /><FieldLabel>{t('inspector.properties')}</FieldLabel><textarea value={connection.properties} onChange={(event) => setConnection({ ...connection, properties: event.target.value })} /><div className="button-row"><button className="primary" onClick={createConnection} disabled={!connection.target}>{t('inspector.create')}</button><button onClick={() => setPendingConnection(null)}>{t('inspector.cancel')}</button></div></section>}
        {newNodeOpen && <section><NodeEditor value={newNode} onChange={setNewNode} onSubmit={addNode} submitLabel={t('nodeEditor.addNode')} /></section>}
        {selectedNode && !pendingConnection && !newNodeOpen && <section><NodeEditor value={editNode} onChange={setEditNode} onSubmit={saveNode} submitLabel={t('nodeEditor.saveChanges')} /><div className="button-row inspector-actions"><button onClick={() => expandNeighbors('both')}>{neighborOffset ? t('inspector.moreNeighbors') : t('inspector.expandNeighbors')}</button><button onClick={connectSelected}>{t('inspector.connect')}</button></div><div className="button-row inspector-actions"><button className="danger" onClick={removeNode}>{t('inspector.deleteNode')}</button></div></section>}
        {selectedEdge && !pendingConnection && !newNodeOpen && <section><p className="hint">{selectedEdge.start} → {selectedEdge.end}</p><FieldLabel>{t('inspector.properties')}</FieldLabel><textarea value={editRelationship} onChange={(event) => setEditRelationship(event.target.value)} /><div className="button-row"><button className="primary" onClick={saveRelationship}>{t('inspector.save')}</button><button className="danger" onClick={removeRelationship}>{t('inspector.deleteRelationship')}</button></div></section>}
      </aside>}
      {queryOpen && <QueryPanel open onClose={() => setQueryOpen(false)} onResult={resultHandler} result={queryResult} history={history} setHistory={setHistory} setMessage={setMessage} resizeLabel={t('layout.resizeQuery')} onResize={(delta) => setQueryHeight((value) => clampSize(value - delta, 180, 720))} />}
      <div className={`status toast ${status.error ? 'error' : ''}`} role="status" aria-live="polite" aria-atomic="true">{status.text}</div>
    </main>
  </div>;
}

createRoot(document.getElementById('root')).render(<I18nProvider><App /></I18nProvider>);
