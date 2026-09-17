const tokenPattern = /^[A-Za-z_][A-Za-z0-9_]*$/;

function isPropertyValue(value) {
  if (value === null || typeof value === 'string' || typeof value === 'boolean') return true;
  if (typeof value === 'number') return Number.isFinite(value);
  return Array.isArray(value) && value.every(isPropertyValue);
}

export function parseLabels(text) {
  const labels = String(text || '').split(',').map((value) => value.trim()).filter(Boolean);
  const seen = new Set();
  for (const label of labels) {
    if (!tokenPattern.test(label)) return { error: 'invalidLabel', value: label };
    if (seen.has(label)) return { error: 'duplicateLabel', value: label };
    seen.add(label);
  }
  return { labels };
}

export function parseProperties(text) {
  let properties;
  try {
    properties = JSON.parse(String(text || '{}'));
  } catch {
    return { error: 'invalidJson' };
  }
  if (!properties || Array.isArray(properties) || typeof properties !== 'object') return { error: 'propertiesObject' };
  for (const [key, value] of Object.entries(properties)) {
    if (!key.trim() || !tokenPattern.test(key)) return { error: 'invalidPropertyKey', value: key };
    if (!isPropertyValue(value)) return { error: 'invalidPropertyValue', value: key };
  }
  return { properties };
}

export function validateNodeDraft(draft) {
  const labels = parseLabels(draft.labels);
  if (labels.error) return labels;
  const properties = parseProperties(draft.properties);
  if (properties.error) return properties;
  return { labels: labels.labels, properties: properties.properties };
}

export function validateRelationshipDraft(draft) {
  const type = String(draft.type || '').trim() || 'RELATED_TO';
  if (!tokenPattern.test(type)) return { error: 'invalidRelationshipType', value: type };
  const properties = parseProperties(draft.properties);
  if (properties.error) return properties;
  return { type, properties: properties.properties };
}

export function nodeDraftKey(draft) {
  return JSON.stringify({ labels: String(draft.labels || ''), properties: String(draft.properties || '{}') });
}

export function relationshipDraftKey(draft) {
  return JSON.stringify({ type: String(draft.type || ''), properties: String(draft.properties || '{}') });
}
