import PropTypes from 'prop-types';
import { createContext, useContext, useState, useCallback, useMemo, useEffect, useRef } from 'react';
import { getRunningTasks, getTask, stopTask as stopTaskApi } from 'api/tasks';

// ==============================|| TASK PROGRESS CONTEXT ||============================== //

const TaskProgressContext = createContext(null);
const TaskProgressActionsContext = createContext(null);

// Auto-cleanup completed tasks after this duration (ms)
const COMPLETED_TASK_CLEANUP_DELAY = 3000;

// Grace window before resolving a local task missing from /v1/tasks/running (ms)
const STALE_TASK_GRACE_MS = 2500;

// Fallback reconciliation interval while local tasks are present (ms)
const RECONCILE_INTERVAL_MS = 8000;

// Upper bound for tracked terminal task IDs to prevent duplicate onComplete notifications
const MAX_NOTIFIED_TERMINAL_IDS = 200;

const TERMINAL_STATUSES = new Set(['completed', 'error', 'cancelled']);

function parseTaskResult(rawResult) {
  if (rawResult === null || rawResult === undefined || rawResult === '') {
    return undefined;
  }
  if (typeof rawResult === 'string') {
    try {
      return JSON.parse(rawResult);
    } catch {
      return rawResult;
    }
  }
  return rawResult;
}

function parseStartTime(startedAt) {
  if (!startedAt) return undefined;
  const parsed = new Date(startedAt).getTime();
  return Number.isFinite(parsed) && parsed > 0 ? parsed : undefined;
}

function unwrapTaskList(res) {
  if (Array.isArray(res?.data)) return res.data;
  if (Array.isArray(res)) return res;
  return [];
}

function unwrapTaskItem(res) {
  if (!res || typeof res !== 'object') return null;
  if ('data' in res) {
    return res.data && typeof res.data === 'object' ? res.data : null;
  }
  return res.id ? res : null;
}

function isSameValue(a, b) {
  if (a === b) return true;
  if (!a || !b || typeof a !== 'object' || typeof b !== 'object') return false;
  try {
    return JSON.stringify(a) === JSON.stringify(b);
  } catch {
    return false;
  }
}

// ==============================|| TASK PROGRESS PROVIDER ||============================== //

export function TaskProgressProvider({ children }) {
  // Map of taskId -> taskData
  const [tasks, setTasks] = useState(new Map());

  // Track tasks that are being stopped
  const [stoppingTasks, setStoppingTasks] = useState(new Set());

  // Callbacks to invoke when a task completes
  const onCompleteCallbacksRef = useRef(new Set());

  // Latest tasks snapshot for async reconciliation without re-subscribing effects
  const tasksRef = useRef(tasks);

  // Prevent overlapping reconciliation requests
  const inFlightRef = useRef(false);

  // Track task IDs whose terminal callbacks have already been dispatched
  const notifiedTerminalRef = useRef(new Set());

  // Track scheduled cleanup timers per taskId
  const cleanupTimersRef = useRef(new Map());

  // Track mounted status to guard async updates
  const isMountedRef = useRef(true);

  useEffect(() => {
    tasksRef.current = tasks;
  }, [tasks]);

  useEffect(() => {
    isMountedRef.current = true;
    const timers = cleanupTimersRef.current;
    return () => {
      isMountedRef.current = false;
      timers.forEach((timerId) => clearTimeout(timerId));
      timers.clear();
    };
  }, []);

  // Update or add a task
  const updateTask = useCallback((taskId, taskData) => {
    setTasks((prev) => {
      const newTasks = new Map(prev);
      const existing = newTasks.get(taskId) || {};
      const incomingStatus = taskData.status ?? existing.status;
      const resolvedStatus = existing.status === 'cancelling' && !TERMINAL_STATUSES.has(incomingStatus) ? 'cancelling' : incomingStatus;
      newTasks.set(taskId, {
        ...existing,
        ...taskData,
        taskType: taskData.taskType ?? existing.taskType,
        taskName: taskData.taskName ?? existing.taskName,
        status: resolvedStatus,
        current: typeof taskData.current === 'number' && Number.isFinite(taskData.current) ? taskData.current : existing.current,
        total: typeof taskData.total === 'number' && Number.isFinite(taskData.total) ? taskData.total : existing.total,
        currentItem: taskData.currentItem ?? existing.currentItem,
        message: taskData.message ?? existing.message,
        // Preserve existing startTime, result, and traffic when incoming payload omits them or sends null
        startTime: taskData.startTime || existing.startTime,
        result: taskData.result ?? existing.result,
        traffic: taskData.traffic ?? existing.traffic,
        lastUpdate: Date.now()
      });
      return newTasks;
    });
  }, []);

  // Remove a task
  const removeTask = useCallback((taskId) => {
    const timerId = cleanupTimersRef.current.get(taskId);
    if (timerId) {
      clearTimeout(timerId);
      cleanupTimersRef.current.delete(taskId);
    }

    setTasks((prev) => {
      if (!prev.has(taskId)) return prev;
      const newTasks = new Map(prev);
      newTasks.delete(taskId);
      return newTasks;
    });
    // Also remove from stopping set
    setStoppingTasks((prev) => {
      if (!prev.has(taskId)) return prev;
      const newSet = new Set(prev);
      newSet.delete(taskId);
      return newSet;
    });
  }, []);

  // Schedule auto-removal for a terminal task (idempotent per taskId)
  const scheduleTaskRemoval = useCallback(
    (taskId) => {
      if (!taskId || cleanupTimersRef.current.has(taskId)) {
        return;
      }
      const timerId = setTimeout(() => {
        cleanupTimersRef.current.delete(taskId);
        if (isMountedRef.current) {
          removeTask(taskId);
        }
      }, COMPLETED_TASK_CLEANUP_DELAY);
      cleanupTimersRef.current.set(taskId, timerId);
    },
    [removeTask]
  );

  // Notify registered onComplete callbacks at most once per taskId
  const notifyTaskComplete = useCallback((payload) => {
    const { taskId } = payload;
    if (!taskId || notifiedTerminalRef.current.has(taskId)) {
      return;
    }

    if (notifiedTerminalRef.current.size >= MAX_NOTIFIED_TERMINAL_IDS) {
      const oldestKey = notifiedTerminalRef.current.values().next().value;
      if (oldestKey !== undefined) {
        notifiedTerminalRef.current.delete(oldestKey);
      }
    }
    notifiedTerminalRef.current.add(taskId);

    onCompleteCallbacksRef.current.forEach((callback) => {
      try {
        callback(payload);
      } catch (e) {
        console.error('TaskProgressContext onComplete callback error:', e);
      }
    });
  }, []);

  // Clear all tasks
  const clearAll = useCallback(() => {
    cleanupTimersRef.current.forEach((timerId) => clearTimeout(timerId));
    cleanupTimersRef.current.clear();
    notifiedTerminalRef.current.clear();
    setTasks(new Map());
    setStoppingTasks(new Set());
  }, []);

  // Stop a task
  const stopTask = useCallback(
    async (taskId) => {
      // Mark as stopping
      setStoppingTasks((prev) => new Set(prev).add(taskId));

      try {
        await stopTaskApi(taskId);
        // The actual status update will come via SSE
        // Update local state optimistically
        updateTask(taskId, { status: 'cancelling' });
      } catch (error) {
        console.error('Failed to stop task:', error);
        // Remove from stopping set on error
        setStoppingTasks((prev) => {
          const newSet = new Set(prev);
          newSet.delete(taskId);
          return newSet;
        });
        throw error;
      }
    },
    [updateTask]
  );

  // Check if a task is being stopped
  const isTaskStopping = useCallback(
    (taskId) => {
      return stoppingTasks.has(taskId);
    },
    [stoppingTasks]
  );

  // Handle incoming progress event from SSE
  const handleProgressEvent = useCallback(
    (data) => {
      if (!data) return;
      const { taskId, taskType, taskName, status, current, total, currentItem, result, message, startTime, traffic } = data;

      if (!taskId) return;

      if (TERMINAL_STATUSES.has(status)) {
        // Update task with completed/cancelled/error status, then schedule removal
        updateTask(taskId, {
          taskId,
          taskType,
          taskName,
          status,
          current,
          total,
          currentItem,
          result,
          message,
          traffic
        });

        // Notify all registered callbacks at most once per taskId
        notifyTaskComplete({ taskId, taskType, taskName, status, result });

        // Auto-remove completed tasks after delay
        scheduleTaskRemoval(taskId);
      } else {
        // Ignore stale non-terminal events for tasks already finalized
        if (notifiedTerminalRef.current.has(taskId)) {
          return;
        }

        // Update task progress
        updateTask(taskId, {
          taskId,
          taskType,
          taskName,
          status,
          current,
          total,
          currentItem,
          result,
          message,
          // Always pass startTime from event (every progress event now includes it)
          startTime,
          traffic
        });
      }
    },
    [updateTask, notifyTaskComplete, scheduleTaskRemoval]
  );

  // Finalize a local task from backend task record (or fallback to completed if not found)
  const finalizeLocalTask = useCallback(
    (taskId, backendTask) => {
      if (!isMountedRef.current || !localStorage.getItem('accessToken')) {
        return;
      }

      if (notifiedTerminalRef.current.has(taskId)) {
        return;
      }

      const latestLocal = tasksRef.current.get(taskId);
      if (!latestLocal || TERMINAL_STATUSES.has(latestLocal.status)) {
        return;
      }

      const resolvedStatus = TERMINAL_STATUSES.has(backendTask?.status) ? backendTask.status : 'completed';
      const parsedResult = parseTaskResult(backendTask?.result);
      const resolvedTotal = typeof backendTask?.total === 'number' && backendTask.total > 0 ? backendTask.total : latestLocal.total;
      const resolvedCurrent =
        typeof backendTask?.progress === 'number'
          ? backendTask.progress
          : resolvedStatus === 'completed' && typeof resolvedTotal === 'number'
            ? resolvedTotal
            : latestLocal.current;
      const resolvedTaskType = backendTask?.type || latestLocal.taskType;
      const resolvedTaskName = backendTask?.name || latestLocal.taskName;
      const resolvedCurrentItem = backendTask?.currentItem ?? latestLocal.currentItem;
      const resolvedMessage = backendTask?.message ?? latestLocal.message;
      const resolvedResult = parsedResult !== undefined ? parsedResult : latestLocal.result;

      updateTask(taskId, {
        taskId,
        taskType: resolvedTaskType,
        taskName: resolvedTaskName,
        status: resolvedStatus,
        current: resolvedCurrent,
        total: resolvedTotal,
        currentItem: resolvedCurrentItem,
        result: resolvedResult,
        message: resolvedMessage,
        traffic: latestLocal.traffic
      });

      notifyTaskComplete({
        taskId,
        taskType: resolvedTaskType,
        taskName: resolvedTaskName,
        status: resolvedStatus,
        result: resolvedResult
      });

      scheduleTaskRemoval(taskId);
    },
    [updateTask, notifyTaskComplete, scheduleTaskRemoval]
  );

  // Reconcile local tasks against backend /v1/tasks/running to hydrate active tasks and clear missed terminal events
  const reconcileRunningTasks = useCallback(async () => {
    if (inFlightRef.current || !isMountedRef.current) {
      return;
    }
    if (!localStorage.getItem('accessToken')) {
      return;
    }

    inFlightRef.current = true;
    const reconcileStartedAt = Date.now();

    try {
      const res = await getRunningTasks();
      if (!isMountedRef.current || !localStorage.getItem('accessToken')) {
        return;
      }

      const runningList = unwrapTaskList(res);
      const activeTasks = [];
      const activeRunningMap = new Map();
      const terminalRunningMap = new Map();

      runningList.forEach((t) => {
        if (!t || !t.id) return;
        if (t.status === 'running' || t.status === 'pending') {
          activeTasks.push(t);
          activeRunningMap.set(t.id, t);
        } else if (TERMINAL_STATUSES.has(t.status)) {
          terminalRunningMap.set(t.id, t);
        }
      });

      // 1. Hydrate / sync active backend tasks into local state
      if (activeTasks.length > 0) {
        setTasks((prev) => {
          let changed = false;
          const next = new Map(prev);
          const now = Date.now();

          activeTasks.forEach((backendTask) => {
            const taskId = backendTask.id;
            const existing = next.get(taskId);

            // Never downgrade a task that already reached terminal status locally
            if (notifiedTerminalRef.current.has(taskId) || (existing && TERMINAL_STATUSES.has(existing.status))) {
              return;
            }

            // Skip overwriting if a fresher SSE event arrived while this request was in flight
            if (existing && (existing.lastUpdate || 0) >= reconcileStartedAt) {
              return;
            }

            const parsedStart = parseStartTime(backendTask.startedAt);
            const existingStart = Number.isFinite(existing?.startTime) && existing.startTime > 0 ? existing.startTime : undefined;
            const parsedResult = parseTaskResult(backendTask.result);
            const mappedStatus =
              existing?.status === 'cancelling'
                ? 'cancelling'
                : backendTask.status === 'running'
                  ? 'progress'
                  : backendTask.status;

            const nextTask = {
              ...(existing || {}),
              taskId,
              taskType: backendTask.type || existing?.taskType,
              taskName: backendTask.name ?? existing?.taskName,
              status: mappedStatus,
              current: typeof backendTask.progress === 'number' ? backendTask.progress : existing?.current || 0,
              total: typeof backendTask.total === 'number' ? backendTask.total : existing?.total || 0,
              currentItem: backendTask.currentItem || existing?.currentItem || '',
              message: backendTask.message || existing?.message || '',
              result: parsedResult !== undefined ? parsedResult : existing?.result,
              startTime: existingStart ?? parsedStart,
              traffic: existing?.traffic
            };

            const hasDiff =
              !existing ||
              existing.taskType !== nextTask.taskType ||
              existing.taskName !== nextTask.taskName ||
              existing.status !== nextTask.status ||
              existing.current !== nextTask.current ||
              existing.total !== nextTask.total ||
              existing.currentItem !== nextTask.currentItem ||
              existing.message !== nextTask.message ||
              existing.startTime !== nextTask.startTime ||
              (parsedResult !== undefined && !isSameValue(existing.result, nextTask.result));

            if (hasDiff) {
              nextTask.lastUpdate = now;
              next.set(taskId, nextTask);
              changed = true;
            }
          });

          return changed ? next : prev;
        });
      }

      // 2. Resolve & clean up stale local tasks missing from activeRunningMap
      const now = Date.now();
      const staleMissingTasks = [];

      tasksRef.current.forEach((localTask, taskId) => {
        if (activeRunningMap.has(taskId)) {
          return;
        }

        const ageMs = now - (localTask.lastUpdate || 0);

        // Already terminal locally: force cleanup if its timer was delayed/throttled
        if (TERMINAL_STATUSES.has(localTask.status)) {
          if (ageMs > COMPLETED_TASK_CLEANUP_DELAY + 2000) {
            removeTask(taskId);
          }
          return;
        }

        // Backend still holds the terminal snapshot during its short removal window
        if (terminalRunningMap.has(taskId)) {
          finalizeLocalTask(taskId, terminalRunningMap.get(taskId));
          return;
        }

        // Non-terminal task absent from running list past grace window (avoid racing fresh SSE started events)
        if ((localTask.lastUpdate || 0) < reconcileStartedAt && ageMs >= STALE_TASK_GRACE_MS) {
          staleMissingTasks.push(localTask);
        }
      });

      if (staleMissingTasks.length > 0) {
        await Promise.all(
          staleMissingTasks.map(async (localTask) => {
            let backendTask = null;
            try {
              const taskRes = await getTask(localTask.taskId);
              backendTask = unwrapTaskItem(taskRes);
            } catch (error) {
              console.warn(`Failed to fetch task ${localTask.taskId} during reconciliation:`, error);
            }
            finalizeLocalTask(localTask.taskId, backendTask);
          })
        );
      }
    } catch (error) {
      console.warn('Failed to reconcile running tasks:', error);
    } finally {
      inFlightRef.current = false;
    }
  }, [finalizeLocalTask, removeTask]);

  // Listen for task_progress, sse_connected, sse_disconnected, app-auth-changed, and visibilitychange events
  useEffect(() => {
    const handleWindowEvent = (event) => {
      handleProgressEvent(event.detail);
    };
    const handleSSEConnected = () => {
      reconcileRunningTasks();
    };
    const handleAuthOrDisconnect = () => {
      if (!localStorage.getItem('accessToken')) {
        clearAll();
      }
    };
    const handleVisibilityChange = () => {
      if (document.visibilityState === 'visible') {
        reconcileRunningTasks();
      }
    };

    window.addEventListener('task_progress', handleWindowEvent);
    window.addEventListener('sse_connected', handleSSEConnected);
    window.addEventListener('sse_disconnected', handleAuthOrDisconnect);
    window.addEventListener('app-auth-changed', handleAuthOrDisconnect);
    document.addEventListener('visibilitychange', handleVisibilityChange);

    return () => {
      window.removeEventListener('task_progress', handleWindowEvent);
      window.removeEventListener('sse_connected', handleSSEConnected);
      window.removeEventListener('sse_disconnected', handleAuthOrDisconnect);
      window.removeEventListener('app-auth-changed', handleAuthOrDisconnect);
      document.removeEventListener('visibilitychange', handleVisibilityChange);
    };
  }, [handleProgressEvent, reconcileRunningTasks, clearAll]);

  // Convert tasks Map to array for easier rendering
  const taskList = useMemo(() => Array.from(tasks.values()), [tasks]);

  // Check if there are any active tasks
  const hasActiveTasks = useMemo(() => taskList.length > 0, [taskList]);

  // Periodic fallback reconciliation ONLY while there are active local tasks (zero polling when idle)
  useEffect(() => {
    if (!hasActiveTasks) return undefined;

    const intervalId = setInterval(() => {
      reconcileRunningTasks();
    }, RECONCILE_INTERVAL_MS);

    return () => {
      clearInterval(intervalId);
    };
  }, [hasActiveTasks, reconcileRunningTasks]);

  // Register a callback to be invoked when any task completes
  const registerOnComplete = useCallback((callback) => {
    onCompleteCallbacksRef.current.add(callback);
  }, []);

  // Unregister a previously registered callback
  const unregisterOnComplete = useCallback((callback) => {
    onCompleteCallbacksRef.current.delete(callback);
  }, []);

  const actionsValue = useMemo(
    () => ({
      registerOnComplete,
      unregisterOnComplete
    }),
    [registerOnComplete, unregisterOnComplete]
  );

  const value = useMemo(
    () => ({
      tasks,
      taskList,
      hasActiveTasks,
      updateTask,
      removeTask,
      clearAll,
      handleProgressEvent,
      reconcileRunningTasks,
      registerOnComplete,
      unregisterOnComplete,
      stopTask,
      isTaskStopping,
      stoppingTasks
    }),
    [
      tasks,
      taskList,
      hasActiveTasks,
      updateTask,
      removeTask,
      clearAll,
      handleProgressEvent,
      reconcileRunningTasks,
      registerOnComplete,
      unregisterOnComplete,
      stopTask,
      isTaskStopping,
      stoppingTasks
    ]
  );

  return (
    <TaskProgressActionsContext.Provider value={actionsValue}>
      <TaskProgressContext.Provider value={value}>{children}</TaskProgressContext.Provider>
    </TaskProgressActionsContext.Provider>
  );
}

TaskProgressProvider.propTypes = { children: PropTypes.node };

// ==============================|| useTaskProgress Hooks ||============================== //

export const useTaskProgressActions = () => {
  const context = useContext(TaskProgressActionsContext);
  if (!context) {
    throw new Error('useTaskProgressActions 必须在 TaskProgressProvider 内部使用');
  }
  return context;
};

export function useTaskProgress() {
  const context = useContext(TaskProgressContext);
  if (!context) {
    throw new Error('useTaskProgress 必须在 TaskProgressProvider 内部使用');
  }
  return context;
}

export default TaskProgressContext;
