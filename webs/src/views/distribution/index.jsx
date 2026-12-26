import { startTransition, useEffect, useRef, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { useLocation, useSearchParams } from 'react-router-dom';
import {
  Alert,
  Box,
  Button,
  Checkbox,
  Chip,
  CircularProgress,
  LinearProgress,
  MenuItem,
  Paper,
  Stack,
  Tab,
  Table,
  TableBody,
  TableCell,
  TableContainer,
  TableHead,
  TablePagination,
  TableRow,
  Tabs,
  TextField,
  Typography,
  Tooltip,
  IconButton,
  Popover,
  InputAdornment
} from '@mui/material';
import DevicesIcon from '@mui/icons-material/Devices';
import MapIcon from '@mui/icons-material/Map';
import CellTowerIcon from '@mui/icons-material/CellTower';
import SignalCellularAltIcon from '@mui/icons-material/SignalCellularAlt';
import HubIcon from '@mui/icons-material/Hub';
import PublicIcon from '@mui/icons-material/Public';
import SearchIcon from '@mui/icons-material/Search';
import ClearIcon from '@mui/icons-material/Clear';
import CheckCircleOutlineIcon from '@mui/icons-material/CheckCircleOutline';
import LocationOffIcon from '@mui/icons-material/LocationOff';
import TimerOffIcon from '@mui/icons-material/TimerOff';
import MainCard from 'ui-component/cards/MainCard';
import { IconPlayerPause, IconPlayerPlay, IconPencil, IconTrash } from '@tabler/icons-react';
import { withAlpha } from 'utils/colorUtils';
import { distributionAPI } from 'api/distribution';
import request from 'api/request';
import {
  credentialState,
  cardDeleteButtonSx,
  dateText,
  errorText,
  ExportDialog,
  StatusChip,
  VisitResultChip,
  subscriptionURL,
  distributionSurfaceSx
} from './components/Common';
import CredentialDialog from './components/CredentialDialog';
import CredentialDeleteDialog from './components/CredentialDeleteDialog';
import CardDialog from './components/CardDialog';
import CardConfirmDialog from './components/CardConfirmDialog';
import CopyValueButton from './components/CopyValueButton';
import InlineCredentialName from './components/InlineCredentialName';
import RecordReference from './components/RecordReference';
import IssueDialog from './components/IssueDialog';
import ReviewDialog from './components/ReviewDialog';
import SettingsPanel from './components/SettingsPanel';
import { useRegionRequests } from './RegionRequestContext';

const resources = ['credentials', 'cards', 'region-requests', 'redemptions', 'visits', 'settings'];
const tabKeys = ['credentials', 'cards', 'regionApplications', 'redemptions', 'visits', 'settings'];
const EMPTY_LIST = { items: [], total: 0 };

function formatRedemptionReward(row, t) {
  if (row.gacha_tier > 0) {
    return row.capped
      ? t('distribution.redemptionGachaCapped', { tier: row.gacha_tier, days: row.granted_days ?? 0 })
      : t('distribution.redemptionGacha', { tier: row.gacha_tier, days: row.granted_days ?? 0 });
  }
  if (row.granted_days > 0 || row.capped) {
    return row.capped
      ? t('distribution.redemptionDaysCapped', { days: row.granted_days ?? 0 })
      : t('distribution.redemptionDays', { days: row.granted_days });
  }
  return '';
}

export default function DistributionManagement() {
  const { t } = useTranslation();
  const [searchParams, setSearchParams] = useSearchParams();
  const location = useLocation();
  const tab = Math.max(0, resources.indexOf(searchParams.get('tab')));
  const { count: pendingCount, error: pendingError, refresh: refreshPending } = useRegionRequests();
  const [page, setPage] = useState(0);
  const [keyword, setKeyword] = useState('');
  const [debouncedKeyword, setDebouncedKeyword] = useState('');
  const [filter, setFilter] = useState(tab === 2 ? 'pending' : '');
  const [filterTab, setFilterTab] = useState(tab);
  const [tabData, setTabData] = useState({});
  const data = tabData[tab] || EMPTY_LIST;
  const setData = (updater) => {
    setTabData((prev) => {
      const current = prev[tab] || EMPTY_LIST;
      const next = typeof updater === 'function' ? updater(current) : updater;
      return { ...prev, [tab]: next };
    });
  };
  const [settings, setSettings] = useState(null);
  const [subscriptions, setSubscriptions] = useState([]);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [notice, setNotice] = useState('');
  const [selected, setSelected] = useState([]);
  const [issue, setIssue] = useState(false);
  const [exportValue, setExportValue] = useState('');
  const [credential, setCredential] = useState(null);
  const [credentialDeletion, setCredentialDeletion] = useState(null);
  const [card, setCard] = useState(null);
  const [cardConfirmation, setCardConfirmation] = useState(null);
  const [application, setApplication] = useState(null);
  const [revision, setRevision] = useState(0);
  const [visitStats, setVisitStats] = useState(null);
  const [regionAnchorEl, setRegionAnchorEl] = useState(null);
  const [regionFilterQuery, setRegionFilterQuery] = useState('');
  const prevKeywordRef = useRef(keyword);

  const setKeywordImmediate = (nextKeyword) => {
    const resolved = typeof nextKeyword === 'function' ? nextKeyword(keyword) : nextKeyword;
    prevKeywordRef.current = resolved;
    setKeyword(resolved);
    setDebouncedKeyword(resolved);
  };

  // Debounce ONLY search text input; tab switches, pagination, and filter changes fire immediately.
  useEffect(() => {
    if (prevKeywordRef.current === keyword) return undefined;
    const timer = setTimeout(() => {
      prevKeywordRef.current = keyword;
      setDebouncedKeyword(keyword);
    }, 200);
    return () => clearTimeout(timer);
  }, [keyword]);

  const refresh = () => {
    setRevision((value) => value + 1);
    refreshPending();
  };
  useEffect(() => {
    prevKeywordRef.current = '';
    setFilterTab(tab);
    setPage(0);
    setKeyword('');
    setDebouncedKeyword('');
    setFilter(tab === 2 ? 'pending' : '');
    setSelected((prev) => (prev.length === 0 ? prev : []));
  }, [tab, location.key]);
  // Ensure external URL tab transitions use the target tab's default filter/page on the very first render.
  const activeFilter = filterTab === tab ? filter : tab === 2 ? 'pending' : '';
  const activePage = filterTab === tab ? page : 0;
  const activeDebouncedKeyword = filterTab === tab ? debouncedKeyword : '';
  // New applications and reviews in another tab also refresh the open list.
  const pendingRevision = tab === 2 ? pendingCount : null;
  useEffect(() => {
    Promise.all([distributionAPI.settings(), request.get('/v1/subcription/get')])
      .then(([cfg, subs]) => {
        setSettings(cfg.data);
        setSubscriptions(Array.isArray(subs.data) ? subs.data : subs.data?.items || []);
      })
      .catch((err) => setError(errorText(err, t)));
  }, [t]);
  useEffect(() => {
    if (resources[tab] === 'visits') {
      distributionAPI
        .visitStats()
        .then((res) => {
          setVisitStats(res.data);
        })
        .catch(() => {});
    }
  }, [tab, revision]);

  useEffect(() => {
    if (resources[tab] === 'settings') {
      setBusy(false);
      return undefined;
    }
    let active = true;
    const targetTab = tab;
    setBusy(true);
    setError('');
    (async () => {
      try {
        const result = await distributionAPI.list(resources[targetTab], {
          page: activePage + 1,
          size: 20,
          keyword: activeDebouncedKeyword,
          status: activeFilter
        });
        if (active) {
          if (activePage > 0 && result.data.items.length === 0) setPage(activePage - 1);
          setTabData((prev) => ({ ...prev, [targetTab]: result.data }));
          setSelected((prev) => (prev.length === 0 ? prev : []));
        }
      } catch (err) {
        if (active) setError(errorText(err, t));
      } finally {
        if (active) setBusy(false);
      }
    })();
    return () => {
      active = false;
    };
  }, [tab, activePage, activeDebouncedKeyword, activeFilter, t, revision, pendingRevision]);
  const perform = async (action, reload = true) => {
    setBusy(true);
    setError('');
    setNotice('');
    try {
      await action();
      if (reload) refresh();
    } catch (err) {
      setError(errorText(err, t));
    } finally {
      setBusy(false);
    }
  };
  const exportRows = (rows) =>
    setExportValue({
      text: rows.map((r) => `${r.name}\t${tab === 0 ? subscriptionURL(r.token, settings) : r.code}`).join('\n'),
      codes: tab === 1 ? rows.map((r) => r.code).join('\n') : undefined
    });
  const toggle = (id) => setSelected((items) => (items.includes(id) ? items.filter((v) => v !== id) : [...items, id]));
  const selectable = tab < 2 && !(tab === 0 && filter === 'revoked');
  const columns =
    tab === 0
      ? ['name', 'status', 'resourceSubscription', 'expiresAt', 'allowedCities', 'lastAccess', 'actions']
      : tab === 1
        ? ['name', 'plan', 'status', 'cardDeadline', 'redemptionCount', 'binding', 'actions']
        : tab === 2
          ? ['credential', 'targetCity', 'reason', 'status', 'createdAt', 'actions']
          : tab === 3
            ? ['credential', 'card', 'plan', 'beforeExpiry', 'afterExpiry', 'source', 'createdAt']
            : ['colCredential', 'colClient', 'colIpLocation', 'colResult', 'colTime'];
  return (
    <MainCard title={t('distribution.title')} sx={distributionSurfaceSx}>
      <Stack spacing={3}>
        <Typography color="text.secondary">{t('distribution.description')}</Typography>
        <Tabs
          value={tab}
          onChange={(_, value) => {
            startTransition(() => {
              prevKeywordRef.current = '';
              setFilterTab(value);
              setPage(0);
              setKeyword('');
              setDebouncedKeyword('');
              setFilter(value === 2 ? 'pending' : '');
              setSelected((prev) => (prev.length === 0 ? prev : []));
              setSearchParams({ tab: resources[value] });
            });
          }}
          variant="scrollable"
          scrollButtons="auto"
          aria-label={t('distribution.title')}
        >
          {tabKeys.map((key, i) => (
            <Tab
              key={key}
              id={`distribution-tab-${i}`}
              aria-controls="distribution-panel"
              label={
                <Stack component="span" direction="row" spacing={1} alignItems="center">
                  <span>{t(`distribution.${key}`)}</span>
                  {i === 2 && pendingCount > 0 && (
                    <Chip
                      component="span"
                      size="small"
                      color="error"
                      label={t('distribution.pendingRegionsShort', { count: pendingCount })}
                    />
                  )}
                </Stack>
              }
            />
          ))}
        </Tabs>
        {error && <Alert severity="error">{error}</Alert>}
        {pendingError && (
          <Alert severity="warning" action={<Button onClick={refreshPending}>{t('distribution.refresh')}</Button>}>
            {t('distribution.pendingRegionsFailed')}
          </Alert>
        )}
        <Box role="status" aria-live="polite">
          {notice && (
            <Alert severity="success" role="presentation">
              {notice}
            </Alert>
          )}
        </Box>
        <Box role="tabpanel" id="distribution-panel" aria-labelledby={`distribution-tab-${tab}`}>
          {resources[tab] === 'settings' ? (
            settings && <SettingsPanel initial={settings} subscriptions={subscriptions} onSaved={setSettings} />
          ) : (
            <Stack spacing={2}>
              {tab === 4 && (
                <Box
                  sx={{
                    p: { xs: 1.5, sm: 2 },
                    borderRadius: 2,
                    border: '1px solid',
                    borderColor: 'divider',
                    bgcolor: 'background.default'
                  }}
                >
                  <Box sx={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', mb: 1.5 }}>
                    <Stack direction="row" alignItems="center" spacing={1}>
                      <PublicIcon sx={{ fontSize: 18, color: 'primary.main' }} />
                      <Typography variant="subtitle1" fontWeight={700}>
                        {t('distribution.visitsStatsTitle')}
                      </Typography>
                      {visitStats && (
                        <>
                          <Chip
                            size="small"
                            color="primary"
                            variant="outlined"
                            label={`共 ${visitStats.total_visits || 0} 次 · ${t('distribution.domesticTotal', { count: visitStats.domestic_visits || 0 })}`}
                            sx={{ height: 22, fontSize: '0.72rem', fontWeight: 600 }}
                          />
                          {visitStats.unique_hwids > 0 && (
                            <Chip
                              size="small"
                              variant="outlined"
                              label={`📱 ${t('distribution.uniqueDevices', { count: visitStats.unique_hwids })}`}
                              sx={{ height: 22, fontSize: '0.72rem', fontWeight: 600 }}
                            />
                          )}
                        </>
                      )}
                    </Stack>
                    {(keyword || filter) && (
                      <Button
                        size="small"
                        color="primary"
                        onClick={() => {
                          setKeywordImmediate('');
                          setFilter('');
                          setPage(0);
                        }}
                        sx={{ fontSize: '0.78rem' }}
                      >
                        {t('distribution.clearFilter')}
                      </Button>
                    )}
                  </Box>

                  <Box
                    sx={{
                      display: 'grid',
                      gridTemplateColumns: {
                        xs: 'repeat(2, 1fr)',
                        sm: 'repeat(4, 1fr)',
                        md: 'repeat(7, 1fr)'
                      },
                      gap: 1
                    }}
                  >
                    <Box
                      onClick={(e) => setRegionAnchorEl(e.currentTarget)}
                      sx={{
                        p: 1.25,
                        borderRadius: 1.5,
                        bgcolor: Boolean(regionAnchorEl) || keyword === '中国' ? withAlpha('#1976d2', 0.16) : withAlpha('#1976d2', 0.06),
                        border: '1px solid',
                        borderColor: Boolean(regionAnchorEl) || keyword === '中国' ? '#1976d2' : withAlpha('#1976d2', 0.25),
                        cursor: 'pointer',
                        userSelect: 'none',
                        transition: 'all 0.15s ease',
                        '&:hover': { bgcolor: withAlpha('#1976d2', 0.14) }
                      }}
                    >
                      <Stack direction="row" alignItems="center" spacing={0.75} sx={{ mb: 0.5 }}>
                        <MapIcon sx={{ fontSize: 16, color: '#1976d2' }} />
                        <Typography variant="caption" color="text.secondary" noWrap>
                          {t('distribution.domesticCoverage')}
                        </Typography>
                      </Stack>
                      <Typography variant="subtitle2" fontWeight={700} color="#1976d2" noWrap>
                        {visitStats ? `${visitStats.domestic_regions || 0} 地区 · ${visitStats.domestic_ips || 0} IP` : '—'}
                      </Typography>
                    </Box>

                    <Box
                      onClick={() => {
                        setKeywordImmediate((prev) => (prev === '电信' ? '' : '电信'));
                        setPage(0);
                      }}
                      sx={{
                        p: 1.25,
                        borderRadius: 1.5,
                        bgcolor: keyword === '电信' ? withAlpha('#1890ff', 0.16) : withAlpha('#1890ff', 0.06),
                        border: '1px solid',
                        borderColor: keyword === '电信' ? '#1890ff' : withAlpha('#1890ff', 0.25),
                        cursor: 'pointer',
                        userSelect: 'none',
                        transition: 'all 0.15s ease',
                        '&:hover': { bgcolor: withAlpha('#1890ff', 0.14) }
                      }}
                    >
                      <Stack direction="row" alignItems="center" spacing={0.75} sx={{ mb: 0.5 }}>
                        <CellTowerIcon sx={{ fontSize: 16, color: '#1890ff' }} />
                        <Typography variant="caption" color="text.secondary" noWrap>
                          {t('distribution.telecom')}
                        </Typography>
                      </Stack>
                      <Typography variant="subtitle2" fontWeight={700} color="#1890ff" noWrap>
                        {visitStats?.isps?.telecom || 0} IP
                      </Typography>
                    </Box>

                    <Box
                      onClick={() => {
                        setKeywordImmediate((prev) => (prev === '移动' ? '' : '移动'));
                        setPage(0);
                      }}
                      sx={{
                        p: 1.25,
                        borderRadius: 1.5,
                        bgcolor: keyword === '移动' ? withAlpha('#10b981', 0.16) : withAlpha('#10b981', 0.06),
                        border: '1px solid',
                        borderColor: keyword === '移动' ? '#10b981' : withAlpha('#10b981', 0.25),
                        cursor: 'pointer',
                        userSelect: 'none',
                        transition: 'all 0.15s ease',
                        '&:hover': { bgcolor: withAlpha('#10b981', 0.14) }
                      }}
                    >
                      <Stack direction="row" alignItems="center" spacing={0.75} sx={{ mb: 0.5 }}>
                        <SignalCellularAltIcon sx={{ fontSize: 16, color: '#10b981' }} />
                        <Typography variant="caption" color="text.secondary" noWrap>
                          {t('distribution.mobile')}
                        </Typography>
                      </Stack>
                      <Typography variant="subtitle2" fontWeight={700} color="#10b981" noWrap>
                        {visitStats?.isps?.mobile || 0} IP
                      </Typography>
                    </Box>

                    <Box
                      onClick={() => {
                        setKeywordImmediate((prev) => (prev === '联通' ? '' : '联通'));
                        setPage(0);
                      }}
                      sx={{
                        p: 1.25,
                        borderRadius: 1.5,
                        bgcolor: keyword === '联通' ? withAlpha('#fa8c16', 0.16) : withAlpha('#fa8c16', 0.06),
                        border: '1px solid',
                        borderColor: keyword === '联通' ? '#fa8c16' : withAlpha('#fa8c16', 0.25),
                        cursor: 'pointer',
                        userSelect: 'none',
                        transition: 'all 0.15s ease',
                        '&:hover': { bgcolor: withAlpha('#fa8c16', 0.14) }
                      }}
                    >
                      <Stack direction="row" alignItems="center" spacing={0.75} sx={{ mb: 0.5 }}>
                        <HubIcon sx={{ fontSize: 16, color: '#fa8c16' }} />
                        <Typography variant="caption" color="text.secondary" noWrap>
                          {t('distribution.unicom')}
                        </Typography>
                      </Stack>
                      <Typography variant="subtitle2" fontWeight={700} color="#fa8c16" noWrap>
                        {visitStats?.isps?.unicom || 0} IP
                      </Typography>
                    </Box>

                    <Box
                      onClick={() => {
                        setFilter((prev) => (prev === 'allowed' ? '' : 'allowed'));
                        setPage(0);
                      }}
                      sx={{
                        p: 1.25,
                        borderRadius: 1.5,
                        bgcolor: filter === 'allowed' ? withAlpha('#10b981', 0.16) : withAlpha('#10b981', 0.06),
                        border: '1px solid',
                        borderColor: filter === 'allowed' ? '#10b981' : withAlpha('#10b981', 0.25),
                        cursor: 'pointer',
                        userSelect: 'none',
                        transition: 'all 0.15s ease',
                        '&:hover': { bgcolor: withAlpha('#10b981', 0.14) }
                      }}
                    >
                      <Stack direction="row" alignItems="center" spacing={0.75} sx={{ mb: 0.5 }}>
                        <CheckCircleOutlineIcon sx={{ fontSize: 16, color: '#10b981' }} />
                        <Typography variant="caption" color="text.secondary" noWrap>
                          {t('distribution.statusAllowed')}
                        </Typography>
                      </Stack>
                      <Typography variant="subtitle2" fontWeight={700} color="#10b981" noWrap>
                        {visitStats?.allowed_visits || 0} 次
                      </Typography>
                    </Box>

                    <Box
                      onClick={() => {
                        setFilter((prev) => (prev === 'region_denied' ? '' : 'region_denied'));
                        setPage(0);
                      }}
                      sx={{
                        p: 1.25,
                        borderRadius: 1.5,
                        bgcolor: filter === 'region_denied' ? withAlpha('#fa8c16', 0.16) : withAlpha('#fa8c16', 0.06),
                        border: '1px solid',
                        borderColor: filter === 'region_denied' ? '#fa8c16' : withAlpha('#fa8c16', 0.25),
                        cursor: 'pointer',
                        userSelect: 'none',
                        transition: 'all 0.15s ease',
                        '&:hover': { bgcolor: withAlpha('#fa8c16', 0.14) }
                      }}
                    >
                      <Stack direction="row" alignItems="center" spacing={0.75} sx={{ mb: 0.5 }}>
                        <LocationOffIcon sx={{ fontSize: 16, color: '#fa8c16' }} />
                        <Typography variant="caption" color="text.secondary" noWrap>
                          {t('distribution.statusRegionDenied')}
                        </Typography>
                      </Stack>
                      <Typography variant="subtitle2" fontWeight={700} color="#fa8c16" noWrap>
                        {visitStats?.results?.region_denied || 0} 次
                      </Typography>
                    </Box>

                    <Box
                      onClick={() => {
                        setFilter((prev) => (prev === 'expired' ? '' : 'expired'));
                        setPage(0);
                      }}
                      sx={{
                        p: 1.25,
                        borderRadius: 1.5,
                        bgcolor: filter === 'expired' ? withAlpha('#ef4444', 0.16) : withAlpha('#ef4444', 0.06),
                        border: '1px solid',
                        borderColor: filter === 'expired' ? '#ef4444' : withAlpha('#ef4444', 0.25),
                        cursor: 'pointer',
                        userSelect: 'none',
                        transition: 'all 0.15s ease',
                        '&:hover': { bgcolor: withAlpha('#ef4444', 0.14) }
                      }}
                    >
                      <Stack direction="row" alignItems="center" spacing={0.75} sx={{ mb: 0.5 }}>
                        <TimerOffIcon sx={{ fontSize: 16, color: '#ef4444' }} />
                        <Typography variant="caption" color="text.secondary" noWrap>
                          {t('distribution.statusExpired')}
                        </Typography>
                      </Stack>
                      <Typography variant="subtitle2" fontWeight={700} color="#ef4444" noWrap>
                        {visitStats?.results?.expired || 0} 次
                      </Typography>
                    </Box>
                  </Box>

                  {visitStats?.clients && visitStats.clients.length > 0 && (
                    <Box sx={{ mt: 1.5, pt: 1.25, borderTop: '1px dashed', borderColor: 'divider' }}>
                      <Stack direction="row" alignItems="center" spacing={1} flexWrap="wrap" useFlexGap>
                        <Typography variant="caption" color="text.secondary" sx={{ fontWeight: 600 }}>
                          {t('distribution.clientDistribution')}:
                        </Typography>
                        {visitStats.clients.map((cli) => {
                          const isSel = keyword === cli.name;
                          return (
                            <Chip
                              key={cli.name}
                              size="small"
                              variant={isSel ? 'filled' : 'outlined'}
                              color={isSel ? 'primary' : 'default'}
                              icon={<DevicesIcon sx={{ fontSize: '13px !important' }} />}
                              label={`${cli.name} (${cli.count})`}
                              onClick={() => {
                                setKeywordImmediate((prev) => (prev === cli.name ? '' : cli.name));
                                setPage(0);
                              }}
                              sx={{ height: 22, fontSize: '0.72rem', cursor: 'pointer' }}
                            />
                          );
                        })}
                      </Stack>
                    </Box>
                  )}

                  <Popover
                    open={Boolean(regionAnchorEl)}
                    anchorEl={regionAnchorEl}
                    onClose={() => {
                      setRegionAnchorEl(null);
                      setRegionFilterQuery('');
                    }}
                    anchorOrigin={{ vertical: 'bottom', horizontal: 'left' }}
                    transformOrigin={{ vertical: 'top', horizontal: 'left' }}
                    slotProps={{
                      paper: {
                        sx: {
                          mt: 1,
                          p: 2,
                          width: { xs: 'calc(100vw - 32px)', sm: 460 },
                          borderRadius: 2
                        }
                      }
                    }}
                  >
                    <Box sx={{ mb: 1.5, display: 'flex', alignItems: 'center', justifyContent: 'space-between' }}>
                      <Stack direction="row" alignItems="center" spacing={1}>
                        <MapIcon sx={{ fontSize: 18, color: 'primary.main' }} />
                        <Typography variant="subtitle2" fontWeight={700}>
                          {t('distribution.regionsPopoverTitle')}
                        </Typography>
                        <Chip
                          size="small"
                          label={`${visitStats?.domestic_regions || 0} 地区 · ${visitStats?.domestic_ips || 0} IP`}
                          sx={{ height: 20, fontSize: '0.72rem', fontWeight: 600 }}
                        />
                      </Stack>
                      <IconButton
                        size="small"
                        onClick={() => {
                          setRegionAnchorEl(null);
                          setRegionFilterQuery('');
                        }}
                      >
                        <ClearIcon fontSize="small" />
                      </IconButton>
                    </Box>

                    <Stack direction="row" alignItems="center" spacing={1} sx={{ mb: 1.5 }}>
                      <TextField
                        fullWidth
                        size="small"
                        value={regionFilterQuery}
                        onChange={(e) => setRegionFilterQuery(e.target.value)}
                        placeholder={t('distribution.searchRegionPlaceholder')}
                        slotProps={{
                          input: {
                            startAdornment: (
                              <InputAdornment position="start">
                                <SearchIcon fontSize="small" />
                              </InputAdornment>
                            ),
                            endAdornment: regionFilterQuery ? (
                              <InputAdornment position="end">
                                <IconButton size="small" edge="end" onClick={() => setRegionFilterQuery('')}>
                                  <ClearIcon fontSize="small" />
                                </IconButton>
                              </InputAdornment>
                            ) : null,
                            sx: { height: 32, fontSize: '0.8rem' }
                          }
                        }}
                      />
                      <Chip
                        size="small"
                        label={`全部国内 (${visitStats?.domestic_ips || 0})`}
                        onClick={() => {
                          setKeywordImmediate('中国');
                          setPage(0);
                          setRegionAnchorEl(null);
                          setRegionFilterQuery('');
                        }}
                        variant={keyword === '中国' ? 'filled' : 'outlined'}
                        color="primary"
                        sx={{ height: 30, fontWeight: 600, cursor: 'pointer', flexShrink: 0 }}
                      />
                    </Stack>

                    <Box
                      sx={{
                        maxHeight: 260,
                        overflowY: 'auto',
                        display: 'flex',
                        flexWrap: 'wrap',
                        gap: 0.85,
                        p: 0.25
                      }}
                    >
                      {(visitStats?.regions || [])
                        .filter((r) => !regionFilterQuery.trim() || r.name.toLowerCase().includes(regionFilterQuery.trim().toLowerCase()))
                        .map((reg) => {
                          const isSel = keyword === reg.name;
                          return (
                            <Chip
                              key={reg.name}
                              size="small"
                              variant={isSel ? 'filled' : 'outlined'}
                              color={isSel ? 'primary' : 'default'}
                              label={`${reg.name} (${reg.count})`}
                              onClick={() => {
                                setKeywordImmediate(reg.name);
                                setPage(0);
                                setRegionAnchorEl(null);
                                setRegionFilterQuery('');
                              }}
                              sx={{ height: 26, fontSize: '0.78rem', cursor: 'pointer' }}
                            />
                          );
                        })}
                    </Box>
                  </Popover>
                </Box>
              )}

              <Stack direction={{ xs: 'column', sm: 'row' }} gap={2} alignItems={{ sm: 'center' }} flexWrap="wrap">
                {tab < 2 && (
                  <TextField
                    size="small"
                    label={t(tab === 0 ? 'distribution.searchCredentials' : 'distribution.searchCards')}
                    autoComplete="off"
                    value={keyword}
                    onChange={(e) => {
                      setKeyword(e.target.value);
                      setPage(0);
                    }}
                    sx={{ minWidth: 192, flexGrow: 1 }}
                  />
                )}
                {tab === 4 && (
                  <TextField
                    size="small"
                    label={t('distribution.searchVisits')}
                    placeholder="凭据名称 / IP / 城市 / 客户端..."
                    autoComplete="off"
                    value={keyword}
                    onChange={(e) => {
                      setKeyword(e.target.value);
                      setPage(0);
                    }}
                    sx={{ minWidth: 240, flexGrow: 1 }}
                  />
                )}
                {tab < 3 && (
                  <TextField
                    select
                    size="small"
                    label={t('distribution.status')}
                    value={filter}
                    onChange={(e) => {
                      setFilter(e.target.value);
                      setPage(0);
                    }}
                    sx={{ minWidth: 128 }}
                  >
                    <MenuItem value="">{t(tab === 0 ? 'distribution.notDeleted' : 'distribution.all')}</MenuItem>
                    {(tab === 0
                      ? ['enabled', 'disabled', 'revoked']
                      : tab === 1
                        ? ['enabled', 'disabled']
                        : ['pending', 'approved', 'rejected']
                    ).map((s) => (
                      <MenuItem key={s} value={s}>
                        {t(`distribution.states.${s}`)}
                      </MenuItem>
                    ))}
                  </TextField>
                )}
                {tab === 4 && (
                  <TextField
                    select
                    size="small"
                    label={t('distribution.status')}
                    value={filter}
                    onChange={(e) => {
                      setFilter(e.target.value);
                      setPage(0);
                    }}
                    sx={{ minWidth: 150 }}
                  >
                    <MenuItem value="">{t('distribution.allStatus')}</MenuItem>
                    {[
                      'allowed',
                      'emergency_allowed',
                      'region_denied',
                      'expired',
                      'ua_denied',
                      'country_denied',
                      'location_unavailable',
                      'resources_unavailable',
                      'generation_failed',
                      'inactive',
                      'revoked'
                    ].map((s) => (
                      <MenuItem key={s} value={s}>
                        {t(`distribution.results.${s}`, { defaultValue: s })}
                      </MenuItem>
                    ))}
                  </TextField>
                )}
                <Button variant="outlined" onClick={refresh} disabled={busy}>
                  {t('distribution.refresh')}
                </Button>
                {tab < 2 && (
                  <Button variant="contained" onClick={() => setIssue(true)} disabled={!settings || busy}>
                    {t(tab === 0 ? 'distribution.issueCredentials' : 'distribution.issueCards')}
                  </Button>
                )}
                {tab === 1 && (
                  <Button
                    variant="outlined"
                    disabled={busy}
                    onClick={() =>
                      perform(async () => {
                        try {
                          const result = await distributionAPI.currentFreeCard();
                          exportRows([result.data]);
                        } catch (err) {
                          if (err?.response?.data?.msg === 'card_deleted') setCardConfirmation({ cards: [], reissue: true });
                          else throw err;
                        }
                      })
                    }
                  >
                    {t('distribution.currentFreeCard')}
                  </Button>
                )}
              </Stack>
              {selected.length > 0 && selectable && (
                <Paper variant="outlined" sx={{ p: 2, bgcolor: 'background.default' }}>
                  <Stack direction="row" gap={2} alignItems="center" flexWrap="wrap">
                    <Typography>{t('distribution.selected', { count: selected.length })}</Typography>
                    <Button variant="outlined" onClick={() => exportRows(data.items.filter((r) => selected.includes(r.id)))}>
                      {t('distribution.exportSelected')}
                    </Button>
                    <Button
                      disabled={busy}
                      onClick={() =>
                        perform(async () => {
                          for (const id of selected) {
                            if (tab === 0) {
                              if (data.items.find((r) => r.id === id)?.status !== 'revoked')
                                await distributionAPI.updateCredential(id, { status: 'disabled' });
                            } else await distributionAPI.updateCard(id, { enabled: false });
                          }
                          setNotice(t('distribution.saved'));
                        })
                      }
                    >
                      {t('distribution.disableSelected')}
                    </Button>
                    {tab < 2 && (
                      <Button
                        color="error"
                        sx={cardDeleteButtonSx}
                        startIcon={<IconTrash size={18} />}
                        disabled={busy}
                        onClick={() => {
                          const rows = data.items.filter((r) => selected.includes(r.id));
                          if (tab === 0) setCredentialDeletion(rows);
                          else setCardConfirmation({ cards: rows });
                        }}
                      >
                        {t('distribution.deleteSelected')}
                      </Button>
                    )}
                  </Stack>
                </Paper>
              )}
              <TableContainer component={Paper} variant="outlined" sx={{ position: 'relative' }}>
                {busy && data.items.length > 0 && (
                  <LinearProgress sx={{ position: 'absolute', top: 0, left: 0, right: 0, zIndex: 1, height: 2 }} />
                )}
                <Table
                  size="small"
                  sx={{ minWidth: 768, opacity: busy && data.items.length > 0 ? 0.7 : 1, transition: 'opacity 0.15s ease' }}
                  aria-label={t(`distribution.${tabKeys[tab]}`)}
                >
                  <TableHead>
                    <TableRow>
                      {selectable && (
                        <TableCell padding="checkbox">
                          <Checkbox
                            checked={data.items.length > 0 && selected.length === data.items.length}
                            indeterminate={selected.length > 0 && selected.length < data.items.length}
                            onChange={(e) => setSelected(e.target.checked ? data.items.map((r) => r.id) : [])}
                            slotProps={{ input: { 'aria-label': t('distribution.selectPage') } }}
                          />
                        </TableCell>
                      )}
                      {columns.map((column) => (
                        <TableCell key={column} sx={{ py: 2, bgcolor: 'background.default', whiteSpace: 'nowrap' }}>
                          {t(`distribution.${column}`)}
                        </TableCell>
                      ))}
                    </TableRow>
                  </TableHead>
                  <TableBody>
                    {data.items.map((r) => (
                      <TableRow key={r.id} hover>
                        {selectable && (
                          <TableCell padding="checkbox">
                            <Checkbox
                              checked={selected.includes(r.id)}
                              onChange={() => toggle(r.id)}
                              slotProps={{ input: { 'aria-label': `${t('distribution.select')} ${r.name}` } }}
                            />
                          </TableCell>
                        )}
                        {tab === 0 && (
                          <>
                            <TableCell>
                              <InlineCredentialName
                                credential={r}
                                onSaved={(updated) => {
                                  setData((current) => ({
                                    ...current,
                                    items: current.items.map((item) => (item.id === updated.id ? updated : item))
                                  }));
                                  setNotice(t('distribution.nameSaved'));
                                }}
                              />
                              <Typography variant="caption" color="text.secondary" display="block">
                                #{r.id}
                              </Typography>
                            </TableCell>
                            <TableCell>
                              <StatusChip value={credentialState(r)} />
                              {r.plan && (
                                <Typography variant="caption" display="block" color="text.secondary" sx={{ mt: 0.5 }}>
                                  {t(`distribution.plans.${r.plan}`, { defaultValue: r.plan })}
                                </Typography>
                              )}
                            </TableCell>
                            <TableCell>{subscriptions.find((s) => s.ID === r.subscription_id)?.Name || `#${r.subscription_id}`}</TableCell>
                            <TableCell>{r.permanent ? t('distribution.states.permanent') : dateText(r.expires_at)}</TableCell>
                            <TableCell>
                              {(r.regions || []).map((region) => region.city).join(' / ') || '—'}
                              <Typography variant="caption" display="block" color="text.secondary">
                                {r.regions?.length || 0}/{settings?.region_limit ?? 2}
                              </Typography>
                            </TableCell>
                            <TableCell>
                              {dateText(r.last_access_at)}
                              <Typography variant="caption" display="block" color="text.secondary">
                                {t('distribution.accessCount', { count: r.access_count })}
                              </Typography>
                            </TableCell>
                            <TableCell>
                              <Stack direction="row" spacing={1} sx={{ width: 'max-content', alignItems: 'center' }}>
                                {r.status !== 'revoked' && (
                                  <CopyValueButton
                                    key={subscriptionURL(r.token, settings)}
                                    value={settings ? subscriptionURL(r.token, settings) : ''}
                                    showFormats
                                  />
                                )}
                                <Button size="small" onClick={() => setCredential(r)} sx={{ minHeight: { xs: 44, sm: 36 } }}>
                                  {t('distribution.manage')}
                                </Button>
                                {r.status !== 'revoked' && (
                                  <Button
                                    size="small"
                                    color="error"
                                    startIcon={<IconTrash size={18} />}
                                    disabled={busy}
                                    onClick={() => setCredentialDeletion([r])}
                                    sx={[cardDeleteButtonSx, { minHeight: { xs: 44, sm: 40 } }]}
                                  >
                                    {t('distribution.delete')}
                                  </Button>
                                )}
                              </Stack>
                            </TableCell>
                          </>
                        )}
                        {tab === 1 && (
                          <>
                            <TableCell>
                              {r.name}
                              <Typography variant="caption" display="block" color="text.secondary">
                                #{r.id} · {r.batch}
                              </Typography>
                            </TableCell>
                            <TableCell>
                              <Typography variant="body2">{t(`distribution.plans.${r.kind}`, { defaultValue: r.kind })}</Typography>
                              {r.kind === 'free' && (
                                <Typography variant="caption" display="block" color="text.secondary">
                                  {r.cycle
                                    ? t('distribution.freeCycleTag')
                                    : r.days > 0
                                      ? t('distribution.freeFixedDaysTag', { days: r.days })
                                      : t('distribution.freeGachaTag')}
                                </Typography>
                              )}
                            </TableCell>
                            <TableCell>
                              <StatusChip value={r.enabled ? 'enabled' : 'disabled'} />
                            </TableCell>
                            <TableCell>{dateText(r.ends_at)}</TableCell>
                            <TableCell>{r.redemption_count}</TableCell>
                            <TableCell>{r.bound_credential_id ? `#${r.bound_credential_id}` : '—'}</TableCell>
                            <TableCell>
                              <Stack direction="row" gap={1} sx={{ width: 320, flexWrap: 'wrap', alignItems: 'center', py: 1 }}>
                                <CopyValueButton key={r.code} value={r.code || ''} kind="card" />
                                <Button
                                  size="small"
                                  variant="outlined"
                                  startIcon={<IconPencil size={18} />}
                                  onClick={() => setCard(r)}
                                  disabled={busy}
                                  sx={{ minHeight: { xs: 44, sm: 40 } }}
                                >
                                  {t('distribution.edit')}
                                </Button>
                                <Button
                                  size="small"
                                  variant="outlined"
                                  color="inherit"
                                  startIcon={r.enabled ? <IconPlayerPause size={18} /> : <IconPlayerPlay size={18} />}
                                  disabled={busy}
                                  onClick={() =>
                                    perform(async () => {
                                      await distributionAPI.updateCard(r.id, { enabled: !r.enabled });
                                      setNotice(t(r.enabled ? 'distribution.cardDisabled' : 'distribution.cardEnabled'));
                                    })
                                  }
                                  sx={(theme) => {
                                    const palette = theme.vars?.palette || theme.palette;
                                    const accent = palette[r.enabled ? 'warning' : 'success'].main;
                                    return {
                                      minHeight: { xs: 44, sm: 40 },
                                      color: 'text.primary',
                                      borderColor: 'text.secondary',
                                      bgcolor: withAlpha(accent, 0.16),
                                      '&:hover': { bgcolor: withAlpha(accent, 0.24), borderColor: 'text.primary' }
                                    };
                                  }}
                                >
                                  {t(r.enabled ? 'distribution.disable' : 'distribution.enable')}
                                </Button>
                                <Button size="small" onClick={() => exportRows([r])} sx={{ minHeight: { xs: 44, sm: 40 } }}>
                                  {t('distribution.export')}
                                </Button>
                                <Button
                                  size="small"
                                  color="error"
                                  startIcon={<IconTrash size={18} />}
                                  disabled={busy}
                                  onClick={() => setCardConfirmation({ cards: [r] })}
                                  sx={[cardDeleteButtonSx, { minHeight: { xs: 44, sm: 40 } }]}
                                >
                                  {t('distribution.delete')}
                                </Button>
                              </Stack>
                            </TableCell>
                          </>
                        )}
                        {tab === 2 && (
                          <>
                            <TableCell>
                              <Button
                                onClick={() =>
                                  perform(async () => {
                                    const result = await distributionAPI.getCredential(r.credential_id);
                                    setCredential(result.data);
                                  })
                                }
                              >
                                #{r.credential_id}
                              </Button>
                            </TableCell>
                            <TableCell>
                              {r.province} · {r.city}
                            </TableCell>
                            <TableCell sx={{ maxWidth: 256, overflowWrap: 'anywhere' }}>{r.reason}</TableCell>
                            <TableCell>
                              <StatusChip value={r.status} />
                            </TableCell>
                            <TableCell>{dateText(r.created_at)}</TableCell>
                            <TableCell>
                              {r.status === 'pending' ? (
                                <Button size="small" variant="contained" onClick={() => setApplication(r)}>
                                  {t('distribution.review')}
                                </Button>
                              ) : (
                                r.reply || '—'
                              )}
                            </TableCell>
                          </>
                        )}
                        {tab === 3 && (
                          <>
                            <TableCell>
                              <RecordReference
                                name={r.credential_name}
                                id={r.credential_id}
                                kind="credential"
                                deleted={r.credential_deleted}
                                disabled={busy || !settings}
                                onClick={() =>
                                  perform(async () => {
                                    const result = await distributionAPI.getCredential(r.credential_id);
                                    setCredential(result.data);
                                  }, false)
                                }
                              />
                            </TableCell>
                            <TableCell>
                              <RecordReference
                                name={r.card_name}
                                id={r.card_id}
                                kind="card"
                                deleted={r.card_deleted}
                                disabled={busy}
                                onClick={() =>
                                  perform(async () => {
                                    const result = await distributionAPI.getCard(r.card_id);
                                    setCard(result.data);
                                  }, false)
                                }
                              />
                            </TableCell>
                            <TableCell>
                              <Typography variant="body2">{t(`distribution.plans.${r.kind}`, { defaultValue: r.kind })}</Typography>
                              {formatRedemptionReward(r, t) && (
                                <Typography variant="caption" display="block" color="text.secondary">
                                  {formatRedemptionReward(r, t)}
                                </Typography>
                              )}
                            </TableCell>
                            <TableCell>{dateText(r.before)}</TableCell>
                            <TableCell>{r.permanent ? t('distribution.states.permanent') : dateText(r.after)}</TableCell>
                            <TableCell>{t(`distribution.sources.${r.source}`, { defaultValue: r.source })}</TableCell>
                            <TableCell>{dateText(r.created_at)}</TableCell>
                          </>
                        )}
                        {tab === 4 && (
                          <>
                            <TableCell>
                              {r.credential_id ? (
                                <RecordReference
                                  name={r.credential_name || `#${r.credential_id}`}
                                  id={r.credential_id}
                                  kind="credential"
                                  deleted={r.credential_deleted}
                                  disabled={busy || !settings}
                                  onClick={() =>
                                    perform(async () => {
                                      const result = await distributionAPI.getCredential(r.credential_id);
                                      setCredential(result.data);
                                    }, false)
                                  }
                                />
                              ) : (
                                '—'
                              )}
                            </TableCell>
                            <TableCell>
                              <Stack direction="row" spacing={0.75} alignItems="center">
                                <Tooltip title={r.ua || r.client} placement="top" arrow>
                                  <Chip
                                    size="small"
                                    icon={<DevicesIcon sx={{ fontSize: '14px !important' }} />}
                                    label={r.client || '未知'}
                                    sx={{
                                      height: 24,
                                      fontSize: '0.75rem',
                                      fontWeight: 500,
                                      maxWidth: 150,
                                      '& .MuiChip-label': { px: 0.75, overflow: 'hidden', textOverflow: 'ellipsis' }
                                    }}
                                  />
                                </Tooltip>
                                {r.hwid && (
                                  <Tooltip title={`硬件指纹 (HWID): ${r.hwid}`} arrow>
                                    <Chip
                                      size="small"
                                      variant="outlined"
                                      label={`📱 #${r.hwid.slice(-4)}`}
                                      sx={{ height: 20, fontSize: '0.68rem', fontFamily: 'monospace' }}
                                    />
                                  </Tooltip>
                                )}
                              </Stack>
                            </TableCell>
                            <TableCell>
                              <Stack spacing={0.25}>
                                <Typography variant="body2" sx={{ fontFamily: 'monospace', fontWeight: 600, fontSize: '0.8rem' }}>
                                  {r.ip}
                                </Typography>
                                <Typography variant="caption" color="text.secondary">
                                  {r.location || `${r.province || ''} ${r.city || r.country || ''}`.trim() || '—'}
                                </Typography>
                              </Stack>
                            </TableCell>
                            <TableCell>
                              <VisitResultChip value={r.result} />
                            </TableCell>
                            <TableCell>{dateText(r.created_at)}</TableCell>
                          </>
                        )}
                      </TableRow>
                    ))}
                    {data.items.length === 0 && (
                      <TableRow>
                        <TableCell colSpan={columns.length + (selectable ? 1 : 0)} sx={{ py: 6, textAlign: 'center' }}>
                          {busy ? <CircularProgress size={24} aria-label={t('distribution.loading')} /> : t('distribution.empty')}
                        </TableCell>
                      </TableRow>
                    )}
                  </TableBody>
                </Table>
              </TableContainer>
              <TablePagination
                component="div"
                count={data.total}
                page={page}
                onPageChange={(_, value) => setPage(value)}
                rowsPerPage={20}
                rowsPerPageOptions={[20]}
              />
            </Stack>
          )}
        </Box>
      </Stack>
      {issue && (
        <IssueDialog
          kind={resources[tab]}
          settings={settings}
          subscriptions={subscriptions}
          onClose={() => setIssue(false)}
          onCreated={(rows) => {
            setIssue(false);
            exportRows(rows);
            refresh();
          }}
        />
      )}
      {credential && settings && (
        <CredentialDialog
          credential={credential}
          settings={settings}
          subscriptions={subscriptions}
          onClose={() => setCredential(null)}
          onSaved={refresh}
        />
      )}
      {application && settings && (
        <ReviewDialog
          application={application}
          regionLimit={settings.region_limit ?? 2}
          onClose={() => setApplication(null)}
          onReviewed={() => {
            setApplication(null);
            refresh();
          }}
        />
      )}
      {credentialDeletion && (
        <CredentialDeleteDialog
          credentials={credentialDeletion}
          onClose={() => setCredentialDeletion(null)}
          onDeleted={() => {
            setCredentialDeletion(null);
            setSelected([]);
            setNotice(t('distribution.credentialsDeleted'));
            refresh();
          }}
        />
      )}
      {card && (
        <CardDialog
          card={card}
          onClose={() => setCard(null)}
          onSaved={() => {
            setCard(null);
            setNotice(t('distribution.saved'));
            refresh();
          }}
        />
      )}
      {cardConfirmation && (
        <CardConfirmDialog
          {...cardConfirmation}
          onClose={() => setCardConfirmation(null)}
          onDone={(result) => {
            if (cardConfirmation.reissue) exportRows([result]);
            else setNotice(t('distribution.cardsDeleted'));
            setCardConfirmation(null);
            refresh();
          }}
        />
      )}
      {exportValue && <ExportDialog value={exportValue} onClose={() => setExportValue('')} />}
    </MainCard>
  );
}
