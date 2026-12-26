import PropTypes from 'prop-types';
import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState } from 'react';
import { distributionAPI } from 'api/distribution';

const RegionRequestContext = createContext(null);
const FOCUS_VISIBILITY_COOLDOWN_MS = 10000;

// Mounted only inside AuthGuard. Share one count across the header and page;
// keep pending work separate from dismissible notification history.
export function RegionRequestProvider({ children }) {
  const [count, setCount] = useState(null);
  const [error, setError] = useState(false);
  const active = useRef(false);
  const request = useRef(null);
  const lastFetchAtRef = useRef(0);
  const refresh = useCallback(async () => {
    if (!active.current) return;
    lastFetchAtRef.current = Date.now();
    request.current?.abort();
    const controller = new AbortController();
    request.current = controller;
    try {
      const result = await distributionAPI.pendingRegions(controller.signal);
      if (controller.signal.aborted || !active.current) return;
      if (!Number.isInteger(result.data?.total) || result.data.total < 0) throw new Error('Invalid count');
      setCount(result.data.total);
      setError(false);
    } catch {
      if (!controller.signal.aborted && active.current) setError(true);
    }
  }, []);

  useEffect(() => {
    active.current = true;
    const whenVisible = () => {
      if (document.visibilityState === 'visible') refresh();
    };
    const onFocusOrVisibility = () => {
      if (document.visibilityState !== 'visible') return;
      if (Date.now() - lastFetchAtRef.current < FOCUS_VISIBILITY_COOLDOWN_MS) return;
      refresh();
    };
    refresh();
    const timer = setInterval(whenVisible, 30000);
    window.addEventListener('focus', onFocusOrVisibility);
    document.addEventListener('visibilitychange', onFocusOrVisibility);
    return () => {
      active.current = false;
      request.current?.abort();
      clearInterval(timer);
      window.removeEventListener('focus', onFocusOrVisibility);
      document.removeEventListener('visibilitychange', onFocusOrVisibility);
    };
  }, [refresh]);

  const value = useMemo(() => ({ count, error, refresh }), [count, error, refresh]);
  return <RegionRequestContext.Provider value={value}>{children}</RegionRequestContext.Provider>;
}

RegionRequestProvider.propTypes = { children: PropTypes.node };

export const useRegionRequests = () => useContext(RegionRequestContext);
