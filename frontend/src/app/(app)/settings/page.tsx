'use client';

import { useState, useSyncExternalStore } from 'react';
import { API_BASE, getApiKey, setApiKey, subscribeApiKey } from '@/lib/api';

export default function SettingsPage() {
  // Null on the server, the stored key in the browser.
  const saved = useSyncExternalStore(subscribeApiKey, getApiKey, () => null);
  const [draft, setDraft] = useState('');

  return (
    <div className="container-narrow">
      <div className="page-header">
        <h1 className="page-title">Settings</h1>
      </div>

      <div className="form-field">
        <label className="form-label" htmlFor="api-key">
          API key
        </label>
        <p className="form-description">
          Kept in this browser only and sent to {API_BASE}. Create one with{' '}
          <span className="mono">orch admin bootstrap</span>.
        </p>
        <div className="row gap-2">
          <input
            id="api-key"
            className="form-input flex-1 mono"
            type="password"
            placeholder={saved ? `ak_${saved.split('_')[1] ?? ''}_...` : 'ak_...'}
            value={draft}
            onChange={(e) => setDraft(e.target.value)}
            autoComplete="off"
          />
          <button
            type="button"
            className="btn btn-primary"
            disabled={!draft.trim()}
            onClick={() => {
              setApiKey(draft.trim());
              setDraft('');
            }}
          >
            Save
          </button>
          {saved && (
            <button
              type="button"
              className="btn btn-ghost"
              onClick={() => setApiKey(null)}
            >
              Remove
            </button>
          )}
        </div>
      </div>
    </div>
  );
}
