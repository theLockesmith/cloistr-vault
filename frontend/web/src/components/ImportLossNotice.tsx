import React, { useState } from 'react';
import { AlertCircle, X } from 'lucide-react';
import { useAuth } from '../contexts/AuthContext';

/**
 * The day the import fix went live. CONFIRM BEFORE MERGING: it is in the text
 * users read, and accounts created after it are not shown the notice.
 */
const FIXED_ON = new Date(Date.UTC(2026, 11, 10));
const FIXED_ON_TEXT = '10 December 2026';

/**
 * Until that day, importing a file kept only its last item while saying the
 * import was complete. The server cannot read vaults to tell who was affected,
 * so every account that existed then is told.
 *
 * `dismissible` adds a close button, remembered per account in this browser.
 */
export default function ImportLossNotice({ dismissible = false }: { dismissible?: boolean }) {
  const { user } = useAuth();
  const key = `vault_import_notice_dismissed:${user?.nostr_pubkey || user?.pubkey || user?.id || ''}`;
  const [dismissed, setDismissed] = useState(() => localStorage.getItem(key) !== null);

  const dayAfterFix = FIXED_ON.getTime() + 24 * 60 * 60 * 1000;
  const createdSince = !!user?.created_at && Date.parse(user.created_at) >= dayAfterFix;
  if (createdSince || (dismissible && dismissed)) return null;

  return (
    <div
      role="note"
      aria-label="Check your imported items"
      className="flex items-start gap-3 p-4 mb-4 rounded-lg border border-cloistr-border bg-cloistr-bg-elevated text-sm text-cloistr-text"
    >
      <AlertCircle className="h-5 w-5 flex-shrink-0 mt-0.5 text-cloistr-warning" aria-hidden="true" />
      <div className="flex-1 space-y-1">
        <p className="font-semibold">Check your imported items</p>
        <p>
          Imports made between 23 August and {FIXED_ON_TEXT} may have saved only the last item in
          the file, even though Vault said the import was complete. If you imported a file in that
          time, check that everything is there.
        </p>
        <p>
          If items are missing, import the original file again. Before you confirm, untick anything
          already in your vault, or it will be added twice.
        </p>
      </div>
      {dismissible && (
        <button
          type="button"
          onClick={() => { localStorage.setItem(key, '1'); setDismissed(true); }}
          className="p-2 -m-2 flex items-center justify-center text-cloistr-text-muted hover:text-cloistr-text rounded-md"
          style={{ minHeight: '44px', minWidth: '44px' }}
          aria-label="Dismiss"
        >
          <X className="h-4 w-4" />
        </button>
      )}
    </div>
  );
}
