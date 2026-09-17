import { describe, expect, it } from 'vitest';
import { nodeDraftKey, parseLabels, parseProperties, relationshipDraftKey, validateNodeDraft, validateRelationshipDraft } from './editor-utils.js';

describe('editor validation', () => {
  it('validates labels and property keys', () => {
    expect(parseLabels('Person, _Employee2').labels).toEqual(['Person', '_Employee2']);
    expect(parseLabels('Bad Label').error).toBe('invalidLabel');
    expect(parseLabels('Person, Person').error).toBe('duplicateLabel');
    expect(parseProperties('{"name":"Ada"}').properties).toEqual({ name: 'Ada' });
    expect(parseProperties('{"bad-key":true}').error).toBe('invalidPropertyKey');
  });

  it('returns focused errors for malformed JSON and non-object properties', () => {
    expect(parseProperties('{oops').error).toBe('invalidJson');
    expect(parseProperties('[]').error).toBe('propertiesObject');
    expect(parseProperties('{"nested":{"value":true}}').error).toBe('invalidPropertyValue');
    expect(validateNodeDraft({ labels: 'Person', properties: '{"age": 42}' })).toEqual({ labels: ['Person'], properties: { age: 42 } });
    expect(validateRelationshipDraft({ type: 'KNOWS', properties: '{"since":2020}' })).toEqual({ type: 'KNOWS', properties: { since: 2020 } });
  });

  it('provides stable draft keys for dirty-state comparisons', () => {
    expect(nodeDraftKey({ labels: 'Person', properties: '{}' })).toBe(nodeDraftKey({ labels: 'Person', properties: '{}' }));
    expect(nodeDraftKey({ labels: 'Person', properties: '{}' })).not.toBe(nodeDraftKey({ labels: 'Person', properties: '{"x":1}' }));
    expect(relationshipDraftKey({ type: 'KNOWS', properties: '{}' })).not.toBe(relationshipDraftKey({ type: 'LIKES', properties: '{}' }));
  });
});
