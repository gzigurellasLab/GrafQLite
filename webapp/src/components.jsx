import { useEffect, useRef, useState } from 'react';
import { useI18n } from './i18n.js';
import { api } from './api.js';
import { focusedNodes, isWriteQuery, mergeGraphs, nodeTitle } from './graph-utils.js';
import { downloadText, resultToCSV, resultToJSON } from './result-utils.js';
import { parseLabels, parseProperties } from './editor-utils.js';
import { AlertIcon, ChevronLeftIcon, DatabaseIcon, DownloadIcon, EyeIcon, PlusIcon, XIcon } from '@primer/octicons-react';
import * as XYFlow from '@xyflow/react';

export const STREAM_CHUNK_SIZE = 500;
export const DEFAULT_RELATIONSHIP_LIMIT = 100;
export const MAX_RENDER_NODES = 1200;
export const MAX_RENDER_RELS = 3000;

export function graphToFlow(graph, positions, selected, visibleTypes, showEdgeLabels, edgeStyle) {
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
      markerEnd: { type: XYFlow.MarkerType.ArrowClosed, color: 'var(--edge-arrow)' },
    })),
  };
}

export function graphDisplayStats(graph) {
  const source = graph || { nodes: [], relationships: [] };
  const displayNodes = source.nodes.length <= MAX_RENDER_NODES ? source.nodes : focusedNodes(source, null, MAX_RENDER_NODES);
  const displayIDs = new Set(displayNodes.map((node) => String(node.id)));
  const candidateRelationships = source.relationships.filter((rel) => displayIDs.has(String(rel.start)) && displayIDs.has(String(rel.end)));
  return {
    nodesShown: displayNodes.length,
    nodesTotal: source.nodes.length,
    relationshipsShown: Math.min(candidateRelationships.length, MAX_RENDER_RELS),
    relationshipsTotal: candidateRelationships.length,
    nodeLimited: source.nodes.length > MAX_RENDER_NODES,
    relationshipLimited: candidateRelationships.length > MAX_RENDER_RELS,
  };
}

export function SkeletonBlock({ className = '' }) { return <span className={`skeleton-block ${className}`} aria-hidden="true" />; }

export function ExploreSkeleton() {
  return <div className="initial-skeleton-sidebar"><SkeletonBlock className="skeleton-title" /><SkeletonBlock className="skeleton-search" /><div className="skeleton-stats"><SkeletonBlock /><SkeletonBlock /></div><SkeletonBlock className="skeleton-heading" />{Array.from({ length: 5 }).map((_, index) => <SkeletonBlock key={index} className="skeleton-row" />)}<SkeletonBlock className="skeleton-heading" />{Array.from({ length: 4 }).map((_, index) => <SkeletonBlock key={index} className="skeleton-row" />)}</div>;
}

export function CanvasSkeleton() {
  return <div className="initial-skeleton-canvas"><div className="skeleton-canvas-heading"><SkeletonBlock /><SkeletonBlock /></div><div className="skeleton-canvas-nodes">{Array.from({ length: 6 }).map((_, index) => <SkeletonBlock key={index} />)}</div></div>;
}

export function GraphMark() {
  return <img className="brand-mark" src="/brand/grafqlite-mark.png" alt="GrafQLite icon" />;
}

const flag = (drawing) => `data:image/svg+xml,${encodeURIComponent(`<svg xmlns="http://www.w3.org/2000/svg" width="60" height="40" viewBox="0 0 60 40">${drawing}</svg>`)}`;

const localeFlags = {
  en: {
    labelKey: 'locale.english',
    src: flag('<path fill="#012169" d="M0 0h60v40H0z"/><path stroke="#fff" stroke-width="8" d="m0 0 60 40M60 0 0 40"/><path stroke="#c8102e" stroke-width="3" d="m0 0 60 40M60 0 0 40"/><path stroke="#fff" stroke-width="13" d="M30 0v40M0 20h60"/><path stroke="#c8102e" stroke-width="8" d="M30 0v40M0 20h60"/>'),
  },
  it: {
    labelKey: 'locale.italian',
    src: flag('<path fill="#fff" d="M0 0h60v40H0z"/><path fill="#008c45" d="M0 0h20v40H0z"/><path fill="#cd212a" d="M40 0h20v40H40z"/>'),
  },
};

export function LocalePicker() {
  const { t, locale, setLocale } = useI18n();
  const [open, setOpen] = useState(false);
  const pickerRef = useRef(null);
  const current = localeFlags[locale] || localeFlags.en;
  const currentLabel = t(current.labelKey);

  useEffect(() => {
    if (!open) return undefined;
    const closeOnOutsideClick = (event) => {
      if (!pickerRef.current?.contains(event.target)) setOpen(false);
    };
    const closeOnEscape = (event) => {
      if (event.key === 'Escape') setOpen(false);
    };
    document.addEventListener('mousedown', closeOnOutsideClick);
    document.addEventListener('keydown', closeOnEscape);
    return () => {
      document.removeEventListener('mousedown', closeOnOutsideClick);
      document.removeEventListener('keydown', closeOnEscape);
    };
  }, [open]);

  return <div className="locale-picker" ref={pickerRef}>
    <button type="button" className="locale-trigger" aria-label={`${t('locale.label')}: ${currentLabel}`} aria-haspopup="listbox" aria-expanded={open} onClick={() => setOpen((value) => !value)}>
      <img className="locale-flag" src={current.src} alt="" aria-hidden="true" />
    </button>
    {open && <div className="locale-menu" role="listbox" aria-label={t('locale.label')}>
      {Object.entries(localeFlags).map(([value, option]) => <button type="button" role="option" aria-selected={locale === value} className={`locale-option ${locale === value ? 'active' : ''}`} key={value} onClick={() => { setLocale(value); setOpen(false); }}>
        <img className="locale-flag" src={option.src} alt={t(option.labelKey)} />
      </button>)}
    </div>}
  </div>;
}

export function GraphNode({ data, selected }) {
  const [hovered, setHovered] = useState(false);
  const label = data.labels?.[0] || 'Node';
  const handlesVisible = hovered || selected;
  const handleClass = handlesVisible ? 'connection-handle handles-visible' : 'connection-handle handles-hidden';
  return <div className={`graph-node ${selected ? 'selected' : ''}`} title={`${nodeTitle(data)}\n${data.labels?.join(', ') || 'No labels'}`} onMouseEnter={() => setHovered(true)} onMouseLeave={() => setHovered(false)}>
    <XYFlow.Handle className={`target-handle ${handleClass}`} type="target" position={XYFlow.Position.Left} id="target" />
    <div className="node-orbit"><span className="node-label">{label}</span><strong>{nodeTitle(data)}</strong><small>#{data.id}</small></div>
    <XYFlow.Handle className={`source-handle ${handleClass}`} type="source" position={XYFlow.Position.Right} id="source" />
  </div>;
}

export function ConnectionNodeCard({ node, role, readOnly = false, expanded = false, onToggle }) {
  const { t } = useI18n();
  if (!node) return null;
  return <div className={`connection-node-card ${expanded ? 'expanded' : ''}`}>
    <div className="connection-node-header">
      <div className="connection-node-heading"><span className="connection-node-role">{role}</span><strong>{nodeTitle(node)}</strong><small>{node.labels?.join(' · ') || t('inspector.noLabels')} · #{node.id}</small></div>
      {onToggle && <button type="button" className="icon small lens-button" onClick={onToggle} aria-expanded={expanded} aria-label={expanded ? t('inspector.hideTargetDetails') : t('inspector.inspectTarget')} title={expanded ? t('inspector.hideTargetDetails') : t('inspector.inspectTarget')}><EyeIcon size={16} /></button>}
    </div>
    {readOnly && <span className="connection-readonly">{t('inspector.readOnly')}</span>}
    {expanded && <pre className="connection-node-properties">{JSON.stringify(node.properties || {}, null, 2)}</pre>}
  </div>;
}

export function FieldLabel({ children }) { return <label className="field-label">{children}</label>; }

export function propertyType(value) {
  if (Array.isArray(value)) return 'array';
  if (value === null) return 'null';
  return typeof value;
}

export function castProperty(value, type) {
  if (type === 'number') return Number(value);
  if (type === 'boolean') return value === 'true';
  if (type === 'null') return null;
  if (type === 'array' || type === 'object') { try { return JSON.parse(value); } catch { return value; } }
  return value;
}

export function PropertyFields({ text, onChange, readOnly = false }) {
  const { t } = useI18n();
  const [advanced, setAdvanced] = useState(false);
  const parsed = parseProperties(text);
  const object = parsed.properties || {};
  const valid = !parsed.error;
  const entries = valid ? Object.entries(object) : [];
  const update = (oldKey, patch) => {
    const next = { ...object };
    delete next[oldKey];
    const key = patch.key ?? oldKey;
    next[key] = patch.value === undefined ? object[oldKey] : castProperty(patch.value, patch.type || propertyType(object[oldKey]));
    onChange(JSON.stringify(next, null, 2));
  };
  const add = () => { if (!readOnly) onChange(JSON.stringify({ ...object, new_property: '' }, null, 2)); };
  return <div className="properties-editor">
    <div className="property-toolbar"><span>{t('nodeEditor.properties')}</span><button type="button" onClick={add} disabled={readOnly}><PlusIcon size={12} />{t('nodeEditor.addField')}</button><button type="button" onClick={() => setAdvanced(!advanced)}>{advanced ? t('nodeEditor.fields') : t('nodeEditor.json')}</button></div>
    {!advanced && valid && entries.map(([key, value]) => <div className="property-row" key={key}>
      <input value={key} aria-label="Property key" onChange={(event) => update(key, { key: event.target.value })} disabled={readOnly} />
      <select value={propertyType(value)} onChange={(event) => update(key, { type: event.target.value, value: String(value) })} disabled={readOnly}>{['string', 'number', 'boolean', 'null', 'array', 'object'].map((type) => <option key={type}>{type}</option>)}</select>
      <input value={value === null ? '' : typeof value === 'object' ? JSON.stringify(value) : String(value)} aria-label="Property value" onChange={(event) => update(key, { value: event.target.value })} disabled={readOnly} />
    </div>)}
    {!valid && !advanced && <div className="invalid-json">{t(`validation.${parsed.error}`, { value: parsed.value || '' })}</div>}
    {advanced && <textarea className="json-editor" value={text} onChange={(event) => onChange(event.target.value)} readOnly={readOnly} />}
  </div>;
}

export function NodeEditor({ value, onChange, readOnly = false }) {
  const { t } = useI18n();
  const labels = parseLabels(value.labels);
  const properties = parseProperties(value.properties);
  return <>
    <FieldLabel>{t('nodeEditor.labels')} <small>{t('nodeEditor.labelsHint')}</small></FieldLabel>
    <input value={value.labels} onChange={(event) => onChange({ ...value, labels: event.target.value })} placeholder="Person, Company" disabled={readOnly} />
    {labels.error && <div className="validation-error">{t(`validation.${labels.error}`, { value: labels.value || '' })}</div>}
    <PropertyFields text={value.properties} onChange={(properties) => onChange({ ...value, properties })} readOnly={readOnly} />
    {properties.error && <div className="validation-error">{t(`validation.${properties.error}`, { value: properties.value || '' })}</div>}
  </>;
}

export function cloneJSON(value) { return JSON.parse(JSON.stringify(value)); }

export function ManualPanel({ schema, onSave, setMessage, onClose, onExplore, readOnly = false }) {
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
    if (readOnly) return;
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
    <div className="manual-add"><input value={newField} onChange={(event) => setNewField(event.target.value)} placeholder={t('manual.newField')} disabled={readOnly} /><button onClick={addField} disabled={readOnly}>{t('manual.add')}</button></div>
      {draft && <section className="manual-editor"><div className="manual-editor-heading"><strong>{fieldName}{selectedObserved && selectedObserved.present < selectedObserved.total ? '?' : ''}</strong><small>{selectedObserved ? t('manual.present', { present: selectedObserved.present, total: selectedObserved.total }) : t('manual.documented')}</small></div><FieldLabel>{t('manual.descriptionLabel')}</FieldLabel><input value={draft.description} onChange={(event) => setDraft({ ...draft, description: event.target.value })} placeholder={t('manual.descriptionPlaceholder')} disabled={readOnly} /><FieldLabel>{t('manual.expectedType')}</FieldLabel><input value={draft.type} onChange={(event) => setDraft({ ...draft, type: event.target.value })} placeholder={t('manual.typePlaceholder')} disabled={readOnly} /><FieldLabel>{t('manual.example')}</FieldLabel><input value={draft.example} onChange={(event) => setDraft({ ...draft, example: event.target.value })} placeholder={t('manual.examplePlaceholder')} disabled={readOnly} /><FieldLabel>{t('manual.notes')}</FieldLabel><textarea value={draft.notes} onChange={(event) => setDraft({ ...draft, notes: event.target.value })} placeholder={t('manual.notesPlaceholder')} readOnly={readOnly} /><label className="manual-check"><input type="checkbox" checked={draft.required} onChange={(event) => setDraft({ ...draft, required: event.target.checked })} disabled={readOnly} /> {t('manual.required')}</label><label className="manual-check"><input type="checkbox" checked={draft.deprecated} onChange={(event) => setDraft({ ...draft, deprecated: event.target.checked })} disabled={readOnly} /> {t('manual.deprecated')}</label><button className="primary full-width" onClick={saveField} disabled={readOnly}>{t('manual.saveField')}</button></section>}
      <div className="schema-heading"><span>{t('manual.relationships')}</span></div><div className="schema-list type-list">{observed.relationships.map((item) => <span className="type-chip" key={item.name}>{item.name}<small>{item.count}</small></span>)}</div>
    </>}
  </div>;
}

export function SettingsPanel({ types, visibleTypes, setVisibleTypes, showEdgeLabels, setShowEdgeLabels, edgeStyle, setEdgeStyle, onClose }) {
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

export function EdgeStyleIcon({ style }) {
  const paths = {
    default: 'M4 20 C 14 20, 24 4, 36 4',
    straight: 'M4 20 L36 4',
    smoothstep: 'M4 20 H13 Q18 20 18 15 V9 Q18 4 23 4 H36',
    step: 'M4 20 H19 V4 H36',
    simplebezier: 'M4 20 C 12 8, 28 16, 36 4',
  };
  return <svg className="edge-style-icon" viewBox="0 0 40 24" aria-hidden="true"><path d={paths[style] || paths.default} /></svg>;
}

export function GraphTable({ result }) {
  if (!result) return null;
  return <div className="result-table-wrap"><table><thead><tr>{result.columns.map((column) => <th key={column}>{column}</th>)}</tr></thead><tbody>{result.rows.map((row, rowIndex) => <tr key={rowIndex}>{result.columns.map((_column, columnIndex) => <td key={columnIndex}>{formatValue(row[columnIndex])}</td>)}</tr>)}</tbody></table></div>;
}

export function formatValue(value) {
  if (value === null || value === undefined) return 'null';
  if (typeof value === 'object') return JSON.stringify(value);
  return String(value);
}

export function NodeTable({ filter, refreshToken = 0, onSelect, sourceNodes = null, sourceLabel = 'database', boundedSample = false, onOpenGraphSample }) {
  const { t } = useI18n();
  const [items, setItems] = useState([]);
  const [page, setPage] = useState(0);
  const [pageSize, setPageSize] = useState(50);
  const [hasMore, setHasMore] = useState(false);
  const [total, setTotal] = useState(0);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState('');
  const [retryToken, setRetryToken] = useState(0);

  useEffect(() => {
    let active = true;
    if (sourceNodes !== null) {
      setItems(sourceNodes);
      setPage(0);
      setHasMore(false);
      setTotal(sourceNodes.length);
      setLoading(false);
      setError('');
      return () => { active = false; };
    }
    setLoading(true);
    setError('');
    const params = new URLSearchParams({ q: filter.q, offset: String(page * pageSize), limit: String(pageSize) });
    for (const label of filter.labels || []) params.append('label', label);
    api(`/api/explore?${params}`).then((response) => {
      if (!active) return;
      setItems(response.graph.nodes || []);
      setHasMore(Boolean(response.hasMore));
      setTotal(Number.isFinite(response.total) ? response.total : (response.graph.nodes || []).length);
    }).catch((cause) => { if (active) setError(cause.message); }).finally(() => { if (active) setLoading(false); });
    return () => { active = false; };
  }, [filter.q, (filter.labels || []).join('|'), page, pageSize, sourceNodes, refreshToken, retryToken]);

  useEffect(() => setPage(0), [filter.q, (filter.labels || []).join('|')]);

  const isQueryResult = sourceLabel === 'query';
  const isBoundedSample = sourceLabel === 'database' && boundedSample;
  const firstResult = total === 0 ? 0 : page * pageSize + 1;
  const lastResult = Math.min(page * pageSize + items.length, total);
  return <section className="node-table-view">
    <div className="table-first-heading"><div><span className="eyebrow">{isQueryResult ? t('query.nodeResultEyebrow') : t('explore.tableEyebrow')}</span><h2>{isQueryResult ? t('query.selectNodeResult') : t('explore.selectNode')}</h2></div><span className="table-count">{t('explore.tableCount', { count: total })}</span></div>
    {isBoundedSample && <div className="table-sample-callout"><div><strong>{t('explore.boundedSample')}</strong><span>{t('explore.boundedSampleHelp')}</span></div><button className="primary" onClick={onOpenGraphSample}>{t('explore.openGraphSample')}</button></div>}
    <p className="panel-note">{isQueryResult ? t('query.nodeResultHelp') : t('explore.tableHelp')}</p>
    {loading && <div className="node-table-wrap skeleton-table" aria-label={t('explore.loading')}>{Array.from({ length: 10 }).map((_, index) => <div className="skeleton-table-row" key={index}><SkeletonBlock /><SkeletonBlock /><SkeletonBlock /><SkeletonBlock /></div>)}</div>}
    {error && <div className="table-error" role="alert"><AlertIcon size={16} aria-hidden="true" /><div><strong>{t('explore.searchFailed')}</strong><span>{error}</span></div><button onClick={() => setRetryToken((value) => value + 1)}>{t('explore.retry')}</button></div>}
    {!loading && !error && <div className="node-table-wrap"><table className="node-table"><thead><tr><th>{t('explore.id')}</th><th>{t('explore.labels')}</th><th>{t('explore.name')}</th><th>{t('explore.properties')}</th></tr></thead><tbody>{items.map((node) => <tr key={node.id} tabIndex={0} onClick={() => onSelect(node)} onKeyDown={(event) => { if (event.key === 'Enter' || event.key === ' ') { event.preventDefault(); onSelect(node); } }}><td>#{node.id}</td><td>{node.labels?.join(' · ') || '—'}</td><td>{nodeTitle(node)}</td><td>{Object.keys(node.properties || {}).length}</td></tr>)}</tbody></table>{!items.length && <div className="table-empty">{t(isQueryResult ? 'query.noNodeResult' : 'explore.noMatches')}</div>}</div>}
    <div className="table-pagination"><label>{t('explore.pageSize')} <select value={pageSize} onChange={(event) => { setPageSize(Number(event.target.value)); setPage(0); }}>{[25, 50, 100, 250].map((size) => <option key={size} value={size}>{size}</option>)}</select></label><span>{t('explore.resultsSummary', { from: firstResult, to: lastResult, total })}</span><button disabled={page === 0 || loading} onClick={() => setPage((value) => value - 1)}>{t('explore.previous')}</button><span>{t('explore.page', { page: page + 1 })}</span><button disabled={!hasMore || loading} onClick={() => setPage((value) => value + 1)}>{t('explore.next')}</button></div>
  </section>;
}

export function TableToolbar({ leftOpen, onOpenExplore, onNewNode, onRearrange, queryOpen, onToggleQuery, onBackToTable, readOnly = false }) {
  const { t } = useI18n();
  return <div className="canvas-toolbar table-toolbar">
    {!leftOpen && <button className="icon" onClick={onOpenExplore} title={t('nav.explore')} aria-label={t('nav.explore')}><DatabaseIcon size={16} /></button>}
    {onBackToTable && <button onClick={onBackToTable}><ChevronLeftIcon size={16} />{t('toolbar.backToTable')}</button>}
    <button onClick={onNewNode} disabled={readOnly} title={readOnly ? t('app.readOnlyIndicator') : undefined}><PlusIcon size={16} />{t('toolbar.node')}</button>
    {onBackToTable && <button onClick={onRearrange}>{t('toolbar.rearrange')}</button>}
    <button className={queryOpen ? 'active' : ''} onClick={onToggleQuery}>{t('toolbar.query')}</button>
  </div>;
}

export function QueryPanel({ open, onClose, onResult, onBeforeResult, result, history, setHistory, setMessage, onResize, resizeLabel, readOnly = false }) {
  const { t } = useI18n();
  const [query, setQuery] = useState('MATCH (n)-[r]->(m) RETURN n, r, m LIMIT 50');
  const [params, setParams] = useState('{}');
  const [running, setRunning] = useState(false);
  const [loadingMore, setLoadingMore] = useState(false);
  const [view, setView] = useState('table');
  const abortRef = useRef(null);
  const lastRequestRef = useRef(null);
  if (!open) return null;
  const pageSize = 100;
  function normalizeResult(response) {
    const graph = response.graph || {};
    return {
      ...response,
      rows: response.rows || [],
      graph: { ...graph, nodes: graph.nodes || [], relationships: graph.relationships || [] },
      offset: response.offset || 0,
      limit: response.limit || pageSize,
      totalRows: response.totalRows ?? response.rows?.length ?? 0,
      hasMore: Boolean(response.hasMore ?? response.truncated),
      canPage: response.canPage ?? !Boolean(response.mutated),
      serverLimit: response.serverLimit || 1000,
      truncated: Boolean(response.truncated ?? response.hasMore),
    };
  }
  async function run() {
    if (readOnly && isWriteQuery(query)) {
      setMessage(t('status.readOnlyQueryBlocked'), true);
      return;
    }
    if (onBeforeResult && !onBeforeResult()) return;
    let parsed;
    try { parsed = JSON.parse(params || '{}'); } catch { setMessage('Parameters must be valid JSON.', true); return; }
    abortRef.current = new AbortController(); setRunning(true); setMessage(t('status.queryRunning'), false, true);
    try {
      const request = { query, params: parsed, offset: 0, limit: pageSize };
      lastRequestRef.current = request;
      const response = await api('/api/query', { method: 'POST', signal: abortRef.current.signal, body: JSON.stringify(request) });
      const normalized = normalizeResult(response);
      onResult(normalized); setView('table');
      setHistory((items) => [{ query, params }, ...items.filter((item) => item.query !== query)].slice(0, 20));
      setMessage(t('status.queryComplete'));
    } catch (error) { if (error.name !== 'AbortError') setMessage(error.message, true); }
    finally { setRunning(false); abortRef.current = null; }
  }
  async function loadMore() {
    if (!result?.hasMore || !result.canPage || loadingMore || !lastRequestRef.current) return;
    const request = { ...lastRequestRef.current, offset: result.offset + result.rows.length };
    setLoadingMore(true);
    try {
      const next = normalizeResult(await api('/api/query', { method: 'POST', body: JSON.stringify(request) }));
      onResult({ ...next, offset: result.offset, rows: [...result.rows, ...next.rows], graph: mergeGraphs(result.graph, next.graph) });
    } catch (error) { setMessage(error.message, true); }
    finally { setLoadingMore(false); }
  }
  function exportJSON() { downloadText('grafqlite-query.json', resultToJSON(result), 'application/json;charset=utf-8'); }
  function exportCSV() { downloadText('grafqlite-query.csv', resultToCSV(result), 'text/csv;charset=utf-8'); }
  const graphStats = result ? graphDisplayStats(result.graph) : null;
  return <section className="query-panel">
    <ResizeHandle side="query" axis="y" label={resizeLabel} onResize={onResize} />
    <div className="query-heading"><div><span className="eyebrow">{t('query.workbench')}</span><h2>{t('query.title')}</h2></div><div className="button-row compact"><button onClick={onClose}>{t('query.close')}</button>{running ? <button onClick={() => abortRef.current?.abort()}>{t('query.cancel')}</button> : <button className="primary" onClick={run}>{t('query.run')} <kbd>Ctrl + Enter</kbd></button>}</div></div>
    <textarea className="cypher-editor" value={query} onChange={(event) => setQuery(event.target.value)} onKeyDown={(event) => { if ((event.ctrlKey || event.metaKey) && event.key === 'Enter') { event.preventDefault(); run(); } }} spellCheck="false" />
    <div className="query-options"><input value={params} onChange={(event) => setParams(event.target.value)} aria-label={t('query.parameters')} placeholder='Parameters JSON, e.g. {"id": 1}' /><span>{readOnly ? t('query.readOnlyHelp') : t('query.readsWrites')}</span></div>
    {history.length > 0 && <details><summary>{t('query.history', { count: history.length })}</summary><div className="history-list">{history.map((item, index) => <button key={index} onClick={() => { setQuery(item.query); setParams(JSON.stringify(item.params, null, 2)); }}>{item.query.split('\n')[0].slice(0, 72)}</button>)}</div></details>}
    {result && <div className="query-result">
      <div className="result-toolbar"><div className="result-toolbar-leading"><span>{t('query.rows', { count: result.rows.length })}{result.hasMore ? ` · ${t('query.truncated')}` : ''}</span><div className="button-row compact view-actions"><button className={view === 'table' ? 'active' : ''} onClick={() => setView('table')}>{t('query.table')}</button><button className={view === 'graph' ? 'active' : ''} onClick={() => setView('graph')}>{t('query.graph')}</button></div></div><div className="button-row compact export-actions"><button onClick={exportJSON} title={t('query.exportJSON')}><DownloadIcon size={14} aria-hidden="true" />{t('query.exportJSON')}</button><button onClick={exportCSV} title={t('query.exportCSV')}><DownloadIcon size={14} aria-hidden="true" />{t('query.exportCSV')}</button></div></div>
      {result.hasMore && <div className="query-warning" role="alert"><strong>{t('query.resultWarning', { shown: result.rows.length, total: result.totalRows, limit: result.serverLimit })}</strong><span>{result.canPage ? t('query.resultWarningHelp') : t('query.resultWriteWarning')}</span>{result.canPage && <button className="primary" onClick={loadMore} disabled={loadingMore}>{loadingMore ? t('query.loadingMore') : t('query.loadMore')}</button>}</div>}
      {view === 'table' ? <GraphTable result={result} /> : <div className="result-summary"><span>{t('query.resultSummary', { nodes: graphStats.nodesShown, relationships: graphStats.relationshipsShown })}</span>{(graphStats.nodeLimited || graphStats.relationshipLimited) && <div className="graph-limit-note" role="status">{graphStats.nodeLimited && t('query.graphLimitWarning', { shown: graphStats.nodesShown, total: graphStats.nodesTotal, limit: MAX_RENDER_NODES, kind: t('query.graphNodes') })}{graphStats.relationshipLimited && t('query.graphLimitWarning', { shown: graphStats.relationshipsShown, total: graphStats.relationshipsTotal, limit: MAX_RENDER_RELS, kind: t('query.graphRelationships') })}</div>}</div>}
    </div>}
  </section>;
}

export function readStoredSize(key, fallback) {
  if (typeof localStorage === 'undefined') return fallback;
  const value = Number(localStorage.getItem(key));
  return Number.isFinite(value) && value > 0 ? value : fallback;
}

export function clampSize(value, minimum, maximum) {
  return Math.max(minimum, Math.min(maximum, value));
}

export function ResizeHandle({ side, axis, label, onResize }) {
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
  return <div className={`resize-handle ${side}`} role="separator" aria-label={label} aria-orientation={axis === 'x' ? 'vertical' : 'horizontal'} tabIndex={0} onPointerDown={onPointerDown} onKeyDown={onKeyDown} />;
}
