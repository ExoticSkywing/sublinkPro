import { useState, useEffect, useCallback, useMemo, useRef } from 'react';
import { useLocation, useNavigate } from 'react-router-dom';
import { useTranslation } from 'react-i18next';

// material-ui
import { useTheme } from '@mui/material/styles';
import useMediaQuery from '@mui/material/useMediaQuery';
import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import IconButton from '@mui/material/IconButton';
import Snackbar from '@mui/material/Snackbar';
import Stack from '@mui/material/Stack';
import Tooltip from '@mui/material/Tooltip';

// icons
import AddIcon from '@mui/icons-material/Add';
import FlightIcon from '@mui/icons-material/Flight';
import RefreshIcon from '@mui/icons-material/Refresh';
import SettingsIcon from '@mui/icons-material/Settings';
import SpeedIcon from '@mui/icons-material/Speed';
import TravelExploreIcon from '@mui/icons-material/TravelExplore';

// project imports
import MainCard from 'ui-component/cards/MainCard';
import TaskProgressPanel from 'components/TaskProgressPanel';
import { useTaskProgressActions } from 'contexts/TaskProgressContext';
import ConfirmDialog from 'components/ConfirmDialog';
import Pagination from 'components/Pagination';
import IPDetailsDialog from 'components/IPDetailsDialog';

// api
import {
  getNodes,
  getNodeIds,
  addNodes,
  updateNode,
  deleteNode,
  deleteNodesBatch,
  runSpeedTest,
  getNodeCountries,
  getNodeGroups,
  getNodeSources,
  getNodeProtocols,
  batchUpdateNodeGroup,
  batchUpdateNodeDialerProxy,
  batchUpdateNodeSource,
  batchUpdateNodeCountry,
  getProtocolUIMeta
} from 'api/nodes';
import { getNodeCheckMeta } from 'api/nodeCheck';
import { getTags, batchSetNodeTags, batchRemoveNodeTags } from 'api/tags';

// local components
import {
  NodeDialog,
  SpeedTestDialog,
  ProfileSelectDialog,
  NodeCheckProfilesDrawer,
  BatchGroupDialog,
  BatchDialerProxyDialog,
  BatchTagDialog,
  BatchRemoveTagDialog,
  BatchSourceDialog,
  BatchCountryDialog,
  NodeAddResultDialog,
  NodeDetailsPanel,
  IpObservatoryDialog,
  PuritySettingsDrawer,
  NodeRawProtocolDialog,
  NodeFilters,
  BatchActions,
  NodeMobileList,
  NodeTable
} from './component';
import { buildImportPayloads } from './component/nodeImportUtils';

// utils
import { buildUnlockRulesPayload, setUnlockMeta, SPEED_TEST_TCP_OPTIONS, SPEED_TEST_MIHOMO_OPTIONS } from './utils';

// 模块级元数据短期缓存（60s TTL）：切换侧边栏标签回到节点管理时瞬时渲染筛选项，无 7 路瀑布请求
const NODE_METADATA_CACHE_TTL_MS = 60 * 1000;
let nodeMetadataCache = {
  data: null,
  fetchedAt: 0,
  inFlight: null
};

const getFreshNodeMetadataCache = () => {
  if (nodeMetadataCache.data && Date.now() - nodeMetadataCache.fetchedAt < NODE_METADATA_CACHE_TTL_MS) {
    return nodeMetadataCache.data;
  }
  return null;
};

const invalidateNodeMetadataCache = () => {
  nodeMetadataCache = {
    data: null,
    fetchedAt: 0,
    inFlight: null
  };
};

const patchNodeMetadataCache = (partial) => {
  if (nodeMetadataCache.data) {
    nodeMetadataCache = {
      ...nodeMetadataCache,
      data: { ...nodeMetadataCache.data, ...partial },
      fetchedAt: Date.now()
    };
  }
};

const buildTagColorMap = (tags = []) => {
  const colorMap = {};
  tags.forEach((tag) => {
    colorMap[tag.name] = tag.color || '#1976d2';
  });
  return colorMap;
};

const buildUnlockDiscreteSignature = (rules) =>
  JSON.stringify((Array.isArray(rules) ? rules : []).map((rule) => [rule?.provider || '', rule?.status || '']));

const buildUnlockKeywordSignature = (rules) =>
  JSON.stringify((Array.isArray(rules) ? rules : []).map((rule) => (rule?.keyword || '').trim()));

// 列宽默认配置
const DEFAULT_COLUMN_WIDTHS = {
  checkbox: 48,
  remark: 180,
  protocol: 92,
  group: 120,
  source: 120,
  tags: 112,
  country: 148,
  delay: 130,
  speed: 116,
  ipFeatures: 240,
  actions: 140
};

// ==============================|| 节点管理 ||============================== //

export default function NodeList() {
  const theme = useTheme();
  const { t } = useTranslation();
  const matchDownMd = useMediaQuery(theme.breakpoints.down('md'));
  const location = useLocation();
  const navigate = useNavigate();

  const getSourceFilterFromQuery = useCallback((search) => {
    try {
      const params = new URLSearchParams(search);
      return params.get('source')?.trim() || '';
    } catch (error) {
      console.error('解析节点来源筛选参数失败:', error);
      return '';
    }
  }, []);

  const syncSourceFilterToQuery = useCallback(
    (nextSource) => {
      const params = new URLSearchParams(location.search);
      const currentSource = params.get('source')?.trim() || '';
      const normalizedSource = nextSource?.trim() || '';

      if (currentSource === normalizedSource) {
        return;
      }

      if (normalizedSource) {
        params.set('source', normalizedSource);
      } else {
        params.delete('source');
      }

      const search = params.toString();
      navigate(
        {
          pathname: location.pathname,
          search: search ? `?${search}` : ''
        },
        { replace: true }
      );
    },
    [location.pathname, location.search, navigate]
  );

  // Task progress actions (stable reference; never re-renders NodeList on SSE progress ticks)
  const { registerOnComplete, unregisterOnComplete } = useTaskProgressActions();

  // 初始化读取未过期的模块级元数据缓存，切页返回即刻可见筛选项
  const initialMetadataRef = useRef(undefined);
  if (initialMetadataRef.current === undefined) {
    initialMetadataRef.current = getFreshNodeMetadataCache();
    if (initialMetadataRef.current?.unlockMeta) {
      setUnlockMeta(initialMetadataRef.current.unlockMeta);
    }
  }
  const initialMetadata = initialMetadataRef.current;

  const [nodes, setNodes] = useState([]);
  const [loading, setLoading] = useState(false);
  const [selectedNodes, setSelectedNodes] = useState([]);

  // 确认对话框
  const [confirmOpen, setConfirmOpen] = useState(false);
  const [confirmInfo, setConfirmInfo] = useState({
    title: '',
    content: '',
    action: null
  });

  const openConfirm = useCallback((title, content, action) => {
    setConfirmInfo({ title, content, action });
    setConfirmOpen(true);
  }, []);

  const handleConfirmClose = useCallback(() => {
    setConfirmOpen(false);
  }, []);
  // 节点表单
  const [nodeDialogOpen, setNodeDialogOpen] = useState(false);
  const [isEditNode, setIsEditNode] = useState(false);
  const [currentNode, setCurrentNode] = useState(null);
  const [nodeForm, setNodeForm] = useState({
    name: '',
    nameMode: 'link',
    link: '',
    dialerProxyName: '',
    group: '',
    mergeMode: '2', // 分开模式
    tags: [] // 标签列表
  });
  const [uploadedFiles, setUploadedFiles] = useState([]);
  const [submittingNode, setSubmittingNode] = useState(false);

  // 添加结果汇总弹窗
  const [addResultDialogOpen, setAddResultDialogOpen] = useState(false);
  const [addResult, setAddResult] = useState(null);

  // 原始协议对话框
  const [rawProtocolDialogOpen, setRawProtocolDialogOpen] = useState(false);
  const [rawProtocolNode, setRawProtocolNode] = useState(null);

  // IP 纯净度观测台 & 引擎设置抽屉
  const [observatoryOpen, setObservatoryOpen] = useState(false);
  const [observatoryInitialIp, setObservatoryInitialIp] = useState('');
  const [puritySettingsOpen, setPuritySettingsOpen] = useState(false);

  // 过滤器
  const [searchQuery, setSearchQuery] = useState('');
  const [groupFilter, setGroupFilter] = useState('');
  const [sourceFilter, setSourceFilter] = useState(() => getSourceFilterFromQuery(location.search));
  const [maxDelay, setMaxDelay] = useState('');
  const [minSpeed, setMinSpeed] = useState('');
  const [maxFraudScore, setMaxFraudScore] = useState('');
  const [speedStatusFilter, setSpeedStatusFilter] = useState('');
  const [delayStatusFilter, setDelayStatusFilter] = useState('');
  const [protocolFilter, setProtocolFilter] = useState('');
  const [residentialType, setResidentialType] = useState('');
  const [ipType, setIpType] = useState('');
  const [qualityStatus, setQualityStatus] = useState('');
  const [purityTiers, setPurityTiers] = useState([]);
  const [unlockRules, setUnlockRules] = useState([]);
  const [unlockRuleMode, setUnlockRuleMode] = useState('or');

  // 排序
  const [sortBy, setSortBy] = useState(''); // 'delay' | 'speed' | 'purity' | ''
  const [sortOrder, setSortOrder] = useState('asc'); // 'asc' | 'desc'

  // 列宽配置
  const [columnWidths, setColumnWidths] = useState(() => {
    try {
      const saved = localStorage.getItem('nodes_columnWidths');
      if (saved) {
        const parsed = JSON.parse(saved);
        // 迁移旧格式：将delaySpeed拆分为delay和speed
        if (parsed.delaySpeed && !parsed.delay && !parsed.speed) {
          const halfWidth = Math.floor(parsed.delaySpeed / 2);
          parsed.delay = halfWidth;
          parsed.speed = halfWidth;
          delete parsed.delaySpeed;
        }
        // 一次性平滑升级：为「国家 / 落地IP」双行展示确保足够列宽
        if (!parsed._countryIpV1 && (!parsed.country || parsed.country < 140)) {
          parsed.country = DEFAULT_COLUMN_WIDTHS.country;
          parsed._countryIpV1 = true;
          try {
            localStorage.setItem('nodes_columnWidths', JSON.stringify(parsed));
          } catch {
            // ignore storage write error
          }
        }
        return { ...DEFAULT_COLUMN_WIDTHS, ...parsed };
      }
      return DEFAULT_COLUMN_WIDTHS;
    } catch (error) {
      console.error('Failed to load column widths:', error);
      return DEFAULT_COLUMN_WIDTHS;
    }
  });

  // 分页
  const [page, setPage] = useState(0);
  const [rowsPerPage, setRowsPerPage] = useState(() => {
    const saved = localStorage.getItem('nodes_rowsPerPage');
    return saved ? parseInt(saved, 10) : 20;
  });
  const [totalItems, setTotalItems] = useState(0);

  // 测速配置
  const [speedTestDialogOpen, setSpeedTestDialogOpen] = useState(false);
  // 策略管理
  const [profilesDrawerOpen, setProfilesDrawerOpen] = useState(false);
  const [profileSelectOpen, setProfileSelectOpen] = useState(false);
  const [profileSelectNodeIds, setProfileSelectNodeIds] = useState([]);
  const [speedTestForm, setSpeedTestForm] = useState({
    cron: '',
    enabled: false,
    mode: 'tcp',
    url: '',
    timeout: 5,
    groups: [],
    detect_country: false,
    landing_ip_url: '',
    latency_concurrency: 0,
    speed_concurrency: 1,

    traffic_by_group: true,
    traffic_by_source: true,
    traffic_by_node: false,
    include_handshake: true,
    persist_host: false,
    dns_server: '',
    dns_presets: []
  });

  // 国家筛选
  const [countryFilter, setCountryFilter] = useState([]);
  const [countryOptions, setCountryOptions] = useState(() => initialMetadata?.countries || []);
  // 从后端获取的分组和来源选项
  const [groupOptions, setGroupOptions] = useState(() => initialMetadata?.groups || []);
  const [sourceOptions, setSourceOptions] = useState(() => initialMetadata?.sources || []);
  const [protocolOptions, setProtocolOptions] = useState(() => initialMetadata?.protocols || []);

  // 代理节点选择 - 从后端获取的完整节点列表
  const [proxyNodeOptions, setProxyNodeOptions] = useState([]);
  const [loadingProxyNodes, setLoadingProxyNodes] = useState(false);

  // 批量修改分组
  const [batchGroupDialogOpen, setBatchGroupDialogOpen] = useState(false);
  const [batchGroupValue, setBatchGroupValue] = useState('');

  // 批量修改前置代理
  const [batchDialerProxyDialogOpen, setBatchDialerProxyDialogOpen] = useState(false);
  const [batchDialerProxyValue, setBatchDialerProxyValue] = useState('');

  // 批量修改来源
  const [batchSourceDialogOpen, setBatchSourceDialogOpen] = useState(false);
  const [batchSourceValue, setBatchSourceValue] = useState('');

  // 批量修改国家
  const [batchCountryDialogOpen, setBatchCountryDialogOpen] = useState(false);
  const [batchCountryValue, setBatchCountryValue] = useState('');

  // 标签相关状态
  const [tagFilter, setTagFilter] = useState([]);
  const [excludeTagFilter, setExcludeTagFilter] = useState([]);
  const [tagOptions, setTagOptions] = useState(() => initialMetadata?.tags || []);
  const [tagColorMap, setTagColorMap] = useState(() => initialMetadata?.tagColorMap || {});
  const [batchTagDialogOpen, setBatchTagDialogOpen] = useState(false);
  const [batchTagValue, setBatchTagValue] = useState([]);
  const [batchRemoveTagDialogOpen, setBatchRemoveTagDialogOpen] = useState(false);
  const [batchRemoveTagValue, setBatchRemoveTagValue] = useState([]);

  // IP详情弹窗
  const [ipDialogOpen, setIpDialogOpen] = useState(false);
  const [selectedIP, setSelectedIP] = useState('');

  // 节点详情面板
  const [detailsPanelOpen, setDetailsPanelOpen] = useState(false);
  const [detailsNode, setDetailsNode] = useState(null);

  // 协议 UI 元数据
  const [protocolMeta, setProtocolMeta] = useState(() => initialMetadata?.protocolMeta || []);

  const [snackbar, setSnackbar] = useState({ open: false, message: '', severity: 'success' });

  // 后端已完成过滤和排序，直接使用 nodes 数组
  const filteredNodes = nodes;

  // 防抖定时器与请求/筛选状态引用
  const isMountedRef = useRef(true);
  const isFirstMountRef = useRef(true);
  const prevQuerySnapshotRef = useRef(null);
  const forceImmediateFetchRef = useRef(false);
  const debounceTimerRef = useRef(null);
  const fetchRequestIdRef = useRef(0);
  const prevFilterValuesRef = useRef(null);
  const filterVersionRef = useRef(0);
  const pendingFilterClearRef = useRef(false);
  const isBatchProfileSelectRef = useRef(false);
  const latestProtocolMetaRef = useRef(protocolMeta);
  latestProtocolMetaRef.current = protocolMeta;
  const latestUnlockMetaRef = useRef(initialMetadata?.unlockMeta || null);
  const tagOptionsRef = useRef(tagOptions);
  tagOptionsRef.current = tagOptions;
  const selectedNodesRef = useRef(selectedNodes);
  selectedNodesRef.current = selectedNodes;
  const filteredNodesRef = useRef(filteredNodes);
  filteredNodesRef.current = filteredNodes;
  const totalItemsRef = useRef(totalItems);
  totalItemsRef.current = totalItems;

  const showMessage = useCallback((message, severity = 'success') => {
    setSnackbar({ open: true, message, severity });
  }, []);

  useEffect(() => {
    isMountedRef.current = true;
    return () => {
      isMountedRef.current = false;
    };
  }, []);

  // 获取节点列表（支持过滤和分页参数）
  // 注意：不依赖 page/rowsPerPage，而是通过参数传递，避免触发 filter useEffect 循环
  const fetchNodes = useCallback(
    async (filterParams = {}, options = {}) => {
      const { clearSelection = false } = options;
      const requestId = ++fetchRequestIdRef.current;
      setLoading(true);
      try {
        // 构建过滤参数
        const params = {};
        if (filterParams.search) params.search = filterParams.search;
        if (filterParams.group) params.group = filterParams.group;
        if (filterParams.source) params.source = filterParams.source;
        if (filterParams.maxDelay) params.maxDelay = filterParams.maxDelay;
        if (filterParams.minSpeed) params.minSpeed = filterParams.minSpeed;
        if (filterParams.maxFraudScore) params.maxFraudScore = filterParams.maxFraudScore;
        if (filterParams.speedStatus) params.speedStatus = filterParams.speedStatus;
        if (filterParams.delayStatus) params.delayStatus = filterParams.delayStatus;
        if (filterParams.protocol) params.protocol = filterParams.protocol;
        if (filterParams.residentialType) params.residentialType = filterParams.residentialType;
        if (filterParams.ipType) params.ipType = filterParams.ipType;
        if (filterParams.qualityStatus) params.qualityStatus = filterParams.qualityStatus;
        if (filterParams.purityTiers && filterParams.purityTiers.length > 0) {
          params['purityTiers[]'] = filterParams.purityTiers;
        }
        if (filterParams.unlockRules?.some((rule) => rule.provider || rule.status || rule.keyword)) {
          params.unlockRules = buildUnlockRulesPayload(filterParams.unlockRules);
          params.unlockRuleMode = filterParams.unlockRuleMode || 'or';
        }
        if (filterParams.countries && filterParams.countries.length > 0) {
          params['countries[]'] = filterParams.countries;
        }
        if (filterParams.tags && filterParams.tags.length > 0) {
          params['tags[]'] = filterParams.tags.map((t) => t.name || t);
        }
        if (filterParams.excludeTags && filterParams.excludeTags.length > 0) {
          params['excludeTags[]'] = filterParams.excludeTags.map((t) => t.name || t);
        }
        if (filterParams.sortBy) params.sortBy = filterParams.sortBy;
        if (filterParams.sortOrder) params.sortOrder = filterParams.sortOrder;

        // 分页参数必须通过 filterParams 传递
        const requestedPage = filterParams.page ?? 0;
        params.page = requestedPage + 1; // 后端是1-indexed
        params.pageSize = filterParams.pageSize ?? 20;

        const response = await getNodes(params);
        if (requestId !== fetchRequestIdRef.current) return;

        // 处理分页响应
        const isPaginated = Boolean(response.data && response.data.items !== undefined);
        const items = isPaginated ? response.data.items || [] : response.data || [];
        const responseTotal = isPaginated ? response.data.total || 0 : items.length;

        setNodes(items);
        setTotalItems(responseTotal);

        if (clearSelection) {
          setSelectedNodes((prev) => (prev.length > 0 ? [] : prev));
        } else {
          // 防御性校验：非分页或单页完整结果时，裁剪不在当前结果中的残留/已删除节点 ID
          const isSingleOrCompletePage =
            !isPaginated ||
            (responseTotal === 0 && items.length === 0) ||
            (requestedPage === 0 && (responseTotal || items.length) <= items.length);
          if (isSingleOrCompletePage) {
            const validIds = new Set(items.map((item) => item.ID));
            setSelectedNodes((prev) => {
              if (prev.length === 0) return prev;
              const next = prev.filter((node) => validIds.has(node.ID));
              return next.length === prev.length ? prev : next;
            });
          }
        }
      } catch (error) {
        if (requestId !== fetchRequestIdRef.current) return;
        console.error(error);
        showMessage(error.message || t('nodes.page.messages.loadFailed'), 'error');
      } finally {
        if (requestId === fetchRequestIdRef.current) {
          setLoading(false);
        }
      }
    },
    [showMessage, t]
  );

  // 批量应用元数据状态（在单次 React 渲染批处理中完成）
  const applyMetadataState = useCallback((meta) => {
    if (!meta || !isMountedRef.current) return;
    if (meta.countries !== undefined) setCountryOptions(meta.countries);
    if (meta.groups !== undefined) setGroupOptions(meta.groups);
    if (meta.sources !== undefined) setSourceOptions(meta.sources);
    if (meta.tags !== undefined) {
      setTagOptions(meta.tags);
      setTagColorMap(meta.tagColorMap || buildTagColorMap(meta.tags));
    }
    if (meta.protocolMeta !== undefined) setProtocolMeta(meta.protocolMeta);
    if (meta.protocols !== undefined) setProtocolOptions(meta.protocols);
    if (meta.unlockMeta !== undefined) {
      latestUnlockMetaRef.current = meta.unlockMeta;
      setUnlockMeta(meta.unlockMeta);
    }
  }, []);

  // 批量加载 7 路元数据（Promise.all 单次 flush + 60s 模块级 TTL 缓存）
  const loadInitialMetadata = useCallback(async () => {
    const cached = getFreshNodeMetadataCache();
    if (cached) {
      applyMetadataState(cached);
      return;
    }

    if (!nodeMetadataCache.inFlight) {
      nodeMetadataCache.inFlight = Promise.all([
        getNodeCountries().catch((err) => {
          console.error(err);
          return null;
        }),
        getNodeGroups().catch((err) => {
          console.error(err);
          return null;
        }),
        getNodeSources().catch((err) => {
          console.error(err);
          return null;
        }),
        getTags().catch((err) => {
          console.error(err);
          return null;
        }),
        getProtocolUIMeta().catch((err) => {
          console.error(err);
          return null;
        }),
        getNodeProtocols().catch((err) => {
          console.error(err);
          return null;
        }),
        getNodeCheckMeta().catch((err) => {
          console.error(err);
          return null;
        })
      ])
        .then(([countriesRes, groupsRes, sourcesRes, tagsRes, protocolMetaRes, protocolsRes, checkMetaRes]) => {
          const allSucceeded = Boolean(
            countriesRes && groupsRes && sourcesRes && tagsRes && protocolMetaRes && protocolsRes && checkMetaRes
          );
          const nextMeta = {};
          if (countriesRes) nextMeta.countries = countriesRes.data || [];
          if (groupsRes) nextMeta.groups = [...(groupsRes.data || [])].sort();
          if (sourcesRes) nextMeta.sources = [...(sourcesRes.data || [])].sort();
          if (tagsRes) {
            const tags = tagsRes.data || [];
            nextMeta.tags = tags;
            nextMeta.tagColorMap = buildTagColorMap(tags);
          }
          if (protocolMetaRes) nextMeta.protocolMeta = protocolMetaRes.data || [];
          if (protocolsRes) nextMeta.protocols = protocolsRes.data || [];
          if (checkMetaRes) nextMeta.unlockMeta = checkMetaRes.data || {};

          if (allSucceeded) {
            nodeMetadataCache = {
              data: nextMeta,
              fetchedAt: Date.now(),
              inFlight: null
            };
          } else {
            nodeMetadataCache.inFlight = null;
          }
          return nextMeta;
        })
        .catch((err) => {
          console.error(err);
          nodeMetadataCache.inFlight = null;
          return null;
        });
    }

    const nextMeta = await nodeMetadataCache.inFlight;
    if (nextMeta) {
      applyMetadataState(nextMeta);
    }
  }, [applyMetadataState]);

  // 获取代理节点选项（用于订阅下载代理选择）
  const fetchProxyNodes = useCallback(async () => {
    if (proxyNodeOptions.length > 0) return; // 已加载过则不重复加载
    setLoadingProxyNodes(true);
    try {
      const response = await getNodes({});
      setProxyNodeOptions(response.data || []);
    } catch (error) {
      console.error('获取代理节点列表失败:', error);
    } finally {
      setLoadingProxyNodes(false);
    }
  }, [proxyNodeOptions.length]);

  // 初始化加载：仅发 1 次列表请求 + 1 次批量元数据加载
  useEffect(() => {
    fetchNodes({ page: 0, pageSize: rowsPerPage, source: getSourceFilterFromQuery(location.search) });
    loadInitialMetadata();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  useEffect(() => {
    const nextSourceFilter = getSourceFilterFromQuery(location.search);
    setSourceFilter((prev) => (prev === nextSourceFilter ? prev : nextSourceFilter));
  }, [getSourceFilterFromQuery, location.search]);

  useEffect(() => {
    syncSourceFilterToQuery(sourceFilter);
  }, [sourceFilter, syncSourceFilterToQuery]);

  // 仅在筛选条件发生变化时清空已选节点（排序和分页变化保留当前筛选下的多页选择）
  useEffect(() => {
    const currentFilterValues = [
      searchQuery,
      groupFilter,
      sourceFilter,
      maxDelay,
      minSpeed,
      maxFraudScore,
      speedStatusFilter,
      delayStatusFilter,
      protocolFilter,
      residentialType,
      ipType,
      qualityStatus,
      purityTiers,
      unlockRules,
      unlockRuleMode,
      countryFilter,
      tagFilter,
      excludeTagFilter
    ];

    if (prevFilterValuesRef.current === null) {
      prevFilterValuesRef.current = currentFilterValues;
      return;
    }

    const hasFilterChanged = currentFilterValues.some((value, index) => !Object.is(value, prevFilterValuesRef.current[index]));
    prevFilterValuesRef.current = currentFilterValues;
    if (!hasFilterChanged) {
      return;
    }

    filterVersionRef.current += 1;
    pendingFilterClearRef.current = true;
    setSelectedNodes((prev) => (prev.length > 0 ? [] : prev));
  }, [
    searchQuery,
    groupFilter,
    sourceFilter,
    maxDelay,
    minSpeed,
    maxFraudScore,
    speedStatusFilter,
    delayStatusFilter,
    protocolFilter,
    residentialType,
    ipType,
    qualityStatus,
    purityTiers,
    unlockRules,
    unlockRuleMode,
    countryFilter,
    tagFilter,
    excludeTagFilter
  ]);

  // 监听查询条件变化：
  // 1) 首屏 mount 由 isFirstMountRef 跳过，杜绝双请求；
  // 2) 离散点击控件（分组/来源/状态/协议/纯净度/国家/标签/解锁规则模式/排序/每页数量）0ms 立即请求；
  // 3) 文本输入控件（搜索/延迟阈值/速度阈值/欺诈分阈值/解锁关键词输入）250ms 防抖请求。
  useEffect(() => {
    const unlockPayload = buildUnlockRulesPayload(unlockRules);
    const unlockDiscreteSig = buildUnlockDiscreteSignature(unlockRules);
    const unlockKeywordSig = buildUnlockKeywordSignature(unlockRules);

    const currentSnapshot = {
      discrete: [
        groupFilter,
        sourceFilter,
        speedStatusFilter,
        delayStatusFilter,
        protocolFilter,
        residentialType,
        ipType,
        qualityStatus,
        purityTiers,
        countryFilter,
        tagFilter,
        excludeTagFilter,
        unlockRuleMode,
        sortBy,
        sortOrder,
        rowsPerPage,
        unlockDiscreteSig
      ],
      typed: [searchQuery, maxDelay, minSpeed, maxFraudScore, unlockKeywordSig],
      unlockPayload
    };

    if (isFirstMountRef.current) {
      isFirstMountRef.current = false;
      prevQuerySnapshotRef.current = currentSnapshot;
      return undefined;
    }

    const prevSnapshot = prevQuerySnapshotRef.current;
    prevQuerySnapshotRef.current = currentSnapshot;

    const coreDiscreteChanged =
      !prevSnapshot || currentSnapshot.discrete.slice(0, 16).some((value, index) => !Object.is(value, prevSnapshot.discrete[index]));
    const coreTypedChanged =
      Boolean(prevSnapshot) && currentSnapshot.typed.slice(0, 4).some((value, index) => !Object.is(value, prevSnapshot.typed[index]));
    const unlockPayloadChanged = !prevSnapshot || currentSnapshot.unlockPayload !== prevSnapshot.unlockPayload;
    const unlockDiscreteChanged =
      unlockPayloadChanged && (!prevSnapshot || !Object.is(currentSnapshot.discrete[16], prevSnapshot.discrete[16]));
    const unlockTypedChanged =
      unlockPayloadChanged && !unlockDiscreteChanged && (!prevSnapshot || !Object.is(currentSnapshot.typed[4], prevSnapshot.typed[4]));

    const forceImmediate = forceImmediateFetchRef.current;
    forceImmediateFetchRef.current = false;

    const hasDiscreteChange = coreDiscreteChanged || unlockDiscreteChanged || forceImmediate;
    const hasTypedChange = coreTypedChanged || unlockTypedChanged;

    if (!hasDiscreteChange && !hasTypedChange) {
      return undefined;
    }

    if (debounceTimerRef.current) {
      clearTimeout(debounceTimerRef.current);
      debounceTimerRef.current = null;
    }

    const filterParams = {
      search: searchQuery,
      group: groupFilter,
      source: sourceFilter,
      maxDelay: maxDelay,
      minSpeed: minSpeed,
      maxFraudScore: maxFraudScore,
      speedStatus: speedStatusFilter,
      delayStatus: delayStatusFilter,
      protocol: protocolFilter,
      residentialType: residentialType,
      ipType: ipType,
      qualityStatus: qualityStatus,
      purityTiers: purityTiers,
      unlockRules: unlockRules,
      unlockRuleMode: unlockRuleMode,
      countries: countryFilter,
      tags: tagFilter,
      excludeTags: excludeTagFilter,
      sortBy: sortBy,
      sortOrder: sortOrder,
      page: 0, // 筛选/排序/每页数量变化时重置到第一页
      pageSize: rowsPerPage
    };

    const runFetch = () => {
      const shouldClearSelection = pendingFilterClearRef.current;
      pendingFilterClearRef.current = false;
      setPage(0);
      fetchNodes(filterParams, { clearSelection: shouldClearSelection });
    };

    if (hasDiscreteChange) {
      runFetch();
      return undefined;
    }

    debounceTimerRef.current = setTimeout(() => {
      debounceTimerRef.current = null;
      runFetch();
    }, 250);

    return () => {
      if (debounceTimerRef.current) {
        clearTimeout(debounceTimerRef.current);
        debounceTimerRef.current = null;
      }
    };
  }, [
    searchQuery,
    groupFilter,
    sourceFilter,
    maxDelay,
    minSpeed,
    maxFraudScore,
    speedStatusFilter,
    delayStatusFilter,
    protocolFilter,
    residentialType,
    ipType,
    qualityStatus,
    purityTiers,
    unlockRules,
    unlockRuleMode,
    countryFilter,
    tagFilter,
    excludeTagFilter,
    sortBy,
    sortOrder,
    fetchNodes,
    rowsPerPage
  ]);

  const copyToClipboard = useCallback(
    (text) => {
      navigator.clipboard.writeText(text);
      showMessage(t('common.copied'));
    },
    [showMessage, t]
  );

  const resetFilters = useCallback(() => {
    forceImmediateFetchRef.current = true;
    setSearchQuery('');
    setGroupFilter('');
    setSourceFilter('');
    setMaxDelay('');
    setMinSpeed('');
    setMaxFraudScore('');
    setSpeedStatusFilter('');
    setDelayStatusFilter('');
    setCountryFilter([]);
    setTagFilter([]);
    setExcludeTagFilter([]);
    setProtocolFilter('');
    setResidentialType('');
    setIpType('');
    setQualityStatus('');
    setPurityTiers([]);
    setUnlockRules([]);
    setUnlockRuleMode('or');
    setSortBy('');
    setSortOrder('asc');
    setSelectedNodes([]);
  }, []);

  const currentFiltersSnapshot = {
    search: searchQuery,
    group: groupFilter,
    source: sourceFilter,
    maxDelay: maxDelay,
    minSpeed: minSpeed,
    maxFraudScore: maxFraudScore,
    speedStatus: speedStatusFilter,
    delayStatus: delayStatusFilter,
    protocol: protocolFilter,
    residentialType: residentialType,
    ipType: ipType,
    qualityStatus: qualityStatus,
    purityTiers: purityTiers,
    unlockRules: unlockRules,
    unlockRuleMode: unlockRuleMode,
    countries: countryFilter,
    tags: tagFilter,
    excludeTags: excludeTagFilter,
    sortBy: sortBy,
    sortOrder: sortOrder,
    page: page,
    pageSize: rowsPerPage
  };
  const latestFiltersRef = useRef(currentFiltersSnapshot);
  latestFiltersRef.current = currentFiltersSnapshot;

  const getCurrentFilters = useCallback(() => latestFiltersRef.current, []);

  const buildNodeListParams = useCallback((filters, pagination = {}) => {
    const params = {};
    if (filters.search) params.search = filters.search;
    if (filters.group) params.group = filters.group;
    if (filters.source) params.source = filters.source;
    if (filters.maxDelay) params.maxDelay = filters.maxDelay;
    if (filters.minSpeed) params.minSpeed = filters.minSpeed;
    if (filters.maxFraudScore) params.maxFraudScore = filters.maxFraudScore;
    if (filters.speedStatus) params.speedStatus = filters.speedStatus;
    if (filters.delayStatus) params.delayStatus = filters.delayStatus;
    if (filters.protocol) params.protocol = filters.protocol;
    if (filters.residentialType) params.residentialType = filters.residentialType;
    if (filters.ipType) params.ipType = filters.ipType;
    if (filters.qualityStatus) params.qualityStatus = filters.qualityStatus;
    if (filters.purityTiers && filters.purityTiers.length > 0) {
      params['purityTiers[]'] = filters.purityTiers;
    }
    if (filters.unlockRules?.some((rule) => rule.provider || rule.status || rule.keyword)) {
      params.unlockRules = buildUnlockRulesPayload(filters.unlockRules);
      params.unlockRuleMode = filters.unlockRuleMode || 'or';
    }
    if (filters.countries && filters.countries.length > 0) {
      params['countries[]'] = filters.countries;
    }
    if (filters.tags && filters.tags.length > 0) {
      params['tags[]'] = filters.tags.map((tag) => tag.name || tag);
    }
    if (filters.excludeTags && filters.excludeTags.length > 0) {
      params['excludeTags[]'] = filters.excludeTags.map((tag) => tag.name || tag);
    }
    if (filters.sortBy) params.sortBy = filters.sortBy;
    if (filters.sortOrder) params.sortOrder = filters.sortOrder;
    if (pagination.page !== undefined) params.page = pagination.page;
    if (pagination.pageSize !== undefined) params.pageSize = pagination.pageSize;
    return params;
  }, []);

  // 刷新下拉框选项数据（失效缓存 + Promise.all 单次 flush）
  const refreshFilterOptions = useCallback(async () => {
    invalidateNodeMetadataCache();
    const [countriesRes, groupsRes, sourcesRes, tagsRes, protocolsRes] = await Promise.all([
      getNodeCountries().catch((err) => {
        console.error(err);
        return null;
      }),
      getNodeGroups().catch((err) => {
        console.error(err);
        return null;
      }),
      getNodeSources().catch((err) => {
        console.error(err);
        return null;
      }),
      getTags().catch((err) => {
        console.error(err);
        return null;
      }),
      getNodeProtocols().catch((err) => {
        console.error(err);
        return null;
      })
    ]);

    const nextMeta = {};
    if (countriesRes) nextMeta.countries = countriesRes.data || [];
    if (groupsRes) nextMeta.groups = [...(groupsRes.data || [])].sort();
    if (sourcesRes) nextMeta.sources = [...(sourcesRes.data || [])].sort();
    if (tagsRes) {
      const tags = tagsRes.data || [];
      nextMeta.tags = tags;
      nextMeta.tagColorMap = buildTagColorMap(tags);
    }
    if (protocolsRes) nextMeta.protocols = protocolsRes.data || [];

    applyMetadataState(nextMeta);

    if (countriesRes && groupsRes && sourcesRes && tagsRes && protocolsRes && latestUnlockMetaRef.current) {
      nodeMetadataCache = {
        data: {
          ...nextMeta,
          protocolMeta: latestProtocolMetaRef.current,
          unlockMeta: latestUnlockMetaRef.current
        },
        fetchedAt: Date.now(),
        inFlight: null
      };
    }
  }, [applyMetadataState]);

  const handleRefresh = useCallback(() => {
    fetchNodes(latestFiltersRef.current);
    refreshFilterOptions();
  }, [fetchNodes, refreshFilterOptions]);

  // 监听任务完成，自动刷新节点列表
  useEffect(() => {
    const onTaskComplete = ({ taskType, status }) => {
      // 当测速或订阅更新任务完成时，自动刷新列表
      if (status === 'completed' && (taskType === 'speed_test' || taskType === 'sub_update')) {
        handleRefresh();
      }
    };
    registerOnComplete(onTaskComplete);
    return () => {
      unregisterOnComplete(onTaskComplete);
    };
  }, [registerOnComplete, unregisterOnComplete, handleRefresh]);

  // === 节点操作 ===
  const handleCloseNodeDialog = () => {
    if (submittingNode) return;
    setNodeDialogOpen(false);
    setUploadedFiles([]);
  };

  const handleAddNode = () => {
    setIsEditNode(false);
    setCurrentNode(null);
    setNodeForm({ name: '', nameMode: 'link', link: '', dialerProxyName: '', group: '', mergeMode: '2', tags: [] });
    setUploadedFiles([]);
    setNodeDialogOpen(true);
  };

  const handleEditNode = useCallback((node) => {
    setIsEditNode(true);
    setCurrentNode(node);
    setUploadedFiles([]);
    // 解析节点的标签，将字符串转换为标签对象数组
    let nodeTags = [];
    if (node.Tags) {
      const currentTagOptions = tagOptionsRef.current || [];
      const tagNames = node.Tags.split(',')
        .map((tag) => tag.trim())
        .filter((tag) => tag);
      nodeTags = tagNames.map((name) => {
        const found = currentTagOptions.find((tag) => tag.name === name);
        return found || { name, color: '#1976d2' };
      });
    }
    setNodeForm({
      name: node.Name,
      nameMode: node.NameMode || 'link',
      link: node.Link?.split(',').join('\n') || '',
      dialerProxyName: node.DialerProxyName || '',
      group: node.Group || '',
      mergeMode: '1',
      tags: nodeTags
    });
    setNodeDialogOpen(true);
  }, []);

  const handleOpenRawProtocol = useCallback((node) => {
    setRawProtocolNode(node);
    setRawProtocolDialogOpen(true);
  }, []);

  const handleCloseRawProtocol = useCallback(() => {
    setRawProtocolDialogOpen(false);
    setRawProtocolNode(null);
  }, []);

  const handleRawProtocolUpdate = useCallback(() => {
    handleRefresh();
  }, [handleRefresh]);

  const handleDeleteNode = useCallback(
    async (node) => {
      const displayName = node.EffectiveName || node.Name || node.LinkName;
      openConfirm(t('nodes.page.confirm.deleteTitle'), t('nodes.page.confirm.deleteOne', { name: displayName }), async () => {
        try {
          await deleteNode({ id: node.ID });
          setSelectedNodes((prev) => (prev.some((item) => item.ID === node.ID) ? prev.filter((item) => item.ID !== node.ID) : prev));
          showMessage(t('nodes.page.messages.deleteSuccess'));
          handleRefresh();
        } catch (error) {
          console.error(error);
          showMessage(error.message || t('nodes.page.messages.deleteFailed'), 'error');
        }
      });
    },
    [handleRefresh, openConfirm, showMessage, t]
  );

  const handleBatchDelete = useCallback(async () => {
    const currentSelected = selectedNodesRef.current;
    if (currentSelected.length === 0) {
      showMessage(t('nodes.page.messages.selectDeleteRequired'), 'warning');
      return;
    }
    openConfirm(
      t('nodes.page.confirm.batchDeleteTitle'),
      t('nodes.page.confirm.batchDelete', { count: currentSelected.length }),
      async () => {
        try {
          const ids = currentSelected.map((node) => node.ID);
          await deleteNodesBatch(ids);
          showMessage(t('nodes.page.messages.batchDeleteSuccess', { count: currentSelected.length }));
          setSelectedNodes([]);
          handleRefresh();
        } catch (error) {
          console.error(error);
          showMessage(error.message || t('nodes.page.messages.batchDeleteFailed'), 'error');
        }
      }
    );
  }, [handleRefresh, openConfirm, showMessage, t]);

  const handleBatchExport = useCallback(async () => {
    const currentSelected = selectedNodesRef.current;
    if (currentSelected.length === 0) {
      showMessage(t('nodes.page.messages.selectExportRequired'), 'warning');
      return;
    }

    try {
      let exportNodes = currentSelected;
      if (currentSelected.some((node) => !node.Link)) {
        const selectedIds = new Set(currentSelected.map((node) => node.ID));
        const response = await getNodes(buildNodeListParams(getCurrentFilters(), { page: 1, pageSize: currentSelected.length }));
        const allNodes = response.data?.items !== undefined ? response.data.items || [] : response.data || [];
        exportNodes = allNodes.filter((node) => selectedIds.has(node.ID));
      }

      const links = exportNodes
        .flatMap((node) => (node.Link || '').split(','))
        .map((link) => link.trim())
        .filter(Boolean);

      if (links.length === 0) {
        showMessage(t('nodes.page.messages.exportLinksEmpty'), 'warning');
        return;
      }

      const timestamp = new Date().toISOString().replace(/[:.]/g, '-').slice(0, -5);
      const blob = new Blob(['\ufeff' + links.join('\n')], { type: 'text/plain;charset=utf-8;' });
      const link = document.createElement('a');
      link.href = URL.createObjectURL(blob);
      link.download = `sublinkpro_nodes_${links.length}_${timestamp}.txt`;
      link.click();
      URL.revokeObjectURL(link.href);
      showMessage(t('nodes.page.messages.exportLinksSuccess', { count: links.length }));
    } catch (error) {
      console.error(error);
      showMessage(error.message || t('nodes.page.messages.exportLinksFailed'), 'error');
    }
  }, [buildNodeListParams, getCurrentFilters, showMessage, t]);

  // 批量修改分组
  const handleBatchGroup = useCallback(() => {
    if (selectedNodesRef.current.length === 0) {
      showMessage(t('nodes.page.messages.selectModifyRequired'), 'warning');
      return;
    }
    setBatchGroupValue('');
    setBatchGroupDialogOpen(true);
  }, [showMessage, t]);

  const handleSubmitBatchGroup = async () => {
    try {
      const ids = selectedNodes.map((node) => node.ID);
      await batchUpdateNodeGroup(ids, batchGroupValue);
      showMessage(t('nodes.page.messages.batchGroupSuccess', { count: selectedNodes.length }));
      setSelectedNodes([]);
      setBatchGroupDialogOpen(false);
      fetchNodes(getCurrentFilters());
      // 刷新分组选项并同步元数据缓存
      getNodeGroups()
        .then((res) => {
          const nextGroups = [...(res.data || [])].sort();
          setGroupOptions(nextGroups);
          patchNodeMetadataCache({ groups: nextGroups });
        })
        .catch(() => invalidateNodeMetadataCache());
    } catch (error) {
      console.error(error);
      showMessage(error.message || t('nodes.page.messages.batchGroupFailed'), 'error');
    }
  };

  // 批量修改前置代理
  const handleBatchDialerProxy = useCallback(() => {
    if (selectedNodesRef.current.length === 0) {
      showMessage(t('nodes.page.messages.selectModifyRequired'), 'warning');
      return;
    }
    setBatchDialerProxyValue('');
    fetchProxyNodes();
    setBatchDialerProxyDialogOpen(true);
  }, [fetchProxyNodes, showMessage, t]);

  const handleSubmitBatchDialerProxy = async () => {
    try {
      const ids = selectedNodes.map((node) => node.ID);
      await batchUpdateNodeDialerProxy(ids, batchDialerProxyValue);
      showMessage(t('nodes.page.messages.batchDialerProxySuccess', { count: selectedNodes.length }));
      setSelectedNodes([]);
      setBatchDialerProxyDialogOpen(false);
      fetchNodes(getCurrentFilters());
    } catch (error) {
      console.error(error);
      showMessage(error.message || t('nodes.page.messages.batchDialerProxyFailed'), 'error');
    }
  };

  // 批量修改来源
  const handleBatchSource = useCallback(() => {
    if (selectedNodesRef.current.length === 0) {
      showMessage(t('nodes.page.messages.selectModifyRequired'), 'warning');
      return;
    }
    setBatchSourceValue('');
    setBatchSourceDialogOpen(true);
  }, [showMessage, t]);

  const handleSubmitBatchSource = async () => {
    try {
      const ids = selectedNodes.map((node) => node.ID);
      // 如果值为空，设置为 manual
      const source = batchSourceValue.trim() || 'manual';
      await batchUpdateNodeSource(ids, source);
      showMessage(t('nodes.page.messages.batchSourceSuccess', { count: selectedNodes.length }));
      setSelectedNodes([]);
      setBatchSourceDialogOpen(false);
      fetchNodes(getCurrentFilters());
      // 刷新来源选项并同步元数据缓存
      getNodeSources()
        .then((res) => {
          const nextSources = [...(res.data || [])].sort();
          setSourceOptions(nextSources);
          patchNodeMetadataCache({ sources: nextSources });
        })
        .catch(() => invalidateNodeMetadataCache());
    } catch (error) {
      console.error(error);
      showMessage(error.message || t('nodes.page.messages.batchSourceFailed'), 'error');
    }
  };

  // 批量修改国家
  const handleBatchCountry = useCallback(() => {
    if (selectedNodesRef.current.length === 0) {
      showMessage(t('nodes.page.messages.selectModifyRequired'), 'warning');
      return;
    }
    setBatchCountryValue('');
    setBatchCountryDialogOpen(true);
  }, [showMessage, t]);

  const handleSubmitBatchCountry = async () => {
    try {
      const ids = selectedNodes.map((node) => node.ID);
      await batchUpdateNodeCountry(ids, batchCountryValue);
      showMessage(t('nodes.page.messages.batchCountrySuccess', { count: selectedNodes.length }));
      setSelectedNodes([]);
      setBatchCountryDialogOpen(false);
      fetchNodes(getCurrentFilters());
      // 刷新国家选项并同步元数据缓存
      getNodeCountries()
        .then((res) => {
          const nextCountries = res.data || [];
          setCountryOptions(nextCountries);
          patchNodeMetadataCache({ countries: nextCountries });
        })
        .catch(() => invalidateNodeMetadataCache());
    } catch (error) {
      console.error(error);
      showMessage(error.message || t('nodes.page.messages.batchCountryFailed'), 'error');
    }
  };

  // 批量设置标签
  const handleBatchTag = useCallback(() => {
    if (selectedNodesRef.current.length === 0) {
      showMessage(t('nodes.page.messages.selectTagRequired'), 'warning');
      return;
    }
    setBatchTagValue([]);
    setBatchTagDialogOpen(true);
  }, [showMessage, t]);

  const handleSubmitBatchTag = async () => {
    try {
      const ids = selectedNodes.map((node) => node.ID);
      const tagNames = batchTagValue.map((tag) => tag.name || tag);
      // 使用新的批量设置标签API（覆盖模式）
      await batchSetNodeTags({ nodeIds: ids, tagNames: tagNames });
      showMessage(t('nodes.page.messages.batchTagSuccess', { count: selectedNodes.length }));
      setSelectedNodes([]);
      setBatchTagDialogOpen(false);
      invalidateNodeMetadataCache();
      fetchNodes(getCurrentFilters());
    } catch (error) {
      console.error(error);
      showMessage(error.message || t('nodes.page.messages.batchTagFailed'), 'error');
    }
  };

  // 批量移除标签
  const handleBatchRemoveTag = useCallback(() => {
    if (selectedNodesRef.current.length === 0) {
      showMessage(t('nodes.page.messages.selectRemoveTagRequired'), 'warning');
      return;
    }
    setBatchRemoveTagValue([]);
    setBatchRemoveTagDialogOpen(true);
  }, [showMessage, t]);

  const handleSubmitBatchRemoveTag = async () => {
    try {
      const ids = selectedNodes.map((node) => node.ID);
      const tagNames = batchRemoveTagValue.map((tag) => tag.name || tag);
      await batchRemoveNodeTags({ nodeIds: ids, tagNames: tagNames });
      showMessage(t('nodes.page.messages.batchRemoveTagSuccess', { count: selectedNodes.length }));
      setSelectedNodes([]);
      setBatchRemoveTagDialogOpen(false);
      invalidateNodeMetadataCache();
      fetchNodes(getCurrentFilters());
    } catch (error) {
      console.error(error);
      showMessage(error.message || t('nodes.page.messages.batchRemoveTagFailed'), 'error');
    }
  };

  const handleSubmitNode = async () => {
    if (submittingNode) return;

    // 提取标签名称
    const tagNames = (nodeForm.tags || []).map((t) => t.name || t).join(',');

    if (isEditNode) {
      const isWireGuardConfig = nodeForm.link.includes('[Interface]') && nodeForm.link.includes('[Peer]');
      const isClashYamlConfig = nodeForm.link.includes('proxies:');
      const nodeLinks =
        isWireGuardConfig || isClashYamlConfig
          ? [nodeForm.link.trim()].filter(Boolean)
          : nodeForm.link
              .split(/[\r\n,]/)
              .map((item) => item.trim())
              .filter((item) => item !== '');

      if (nodeLinks.length === 0) {
        showMessage(t('nodes.page.messages.nodeLinkRequired'), 'warning');
        return;
      }

      setSubmittingNode(true);
      try {
        const processedLink = nodeLinks.join(',');
        await updateNode({
          oldname: currentNode.Name,
          oldlink: currentNode.Link,
          link: processedLink,
          name: nodeForm.name.trim(),
          nameMode: nodeForm.nameMode || 'link',
          dialerProxyName: nodeForm.dialerProxyName.trim(),
          group: nodeForm.group.trim(),
          tags: tagNames
        });
        showMessage(t('nodes.page.messages.updateSuccess'));
        setNodeDialogOpen(false);
        setUploadedFiles([]);
        handleRefresh();
      } catch (error) {
        console.error(error);
        showMessage(error.message || t('nodes.page.messages.updateFailed'), 'error');
      } finally {
        setSubmittingNode(false);
      }
      return;
    }

    const payloads = buildImportPayloads(uploadedFiles, nodeForm.link);
    if (payloads.length === 0) {
      showMessage(t('nodes.page.messages.nodeLinkOrFileRequired'), 'warning');
      return;
    }

    setSubmittingNode(true);
    try {
      // 收集所有文件与手动输入链接的添加结果
      const result = { added: 0, skipped: [], failed: [], skippedCount: 0, failedCount: 0 };
      for (const item of payloads) {
        try {
          const res = await addNodes({
            link: item.payload,
            name: '',
            dialerProxyName: nodeForm.dialerProxyName.trim(),
            group: nodeForm.group.trim(),
            tags: tagNames
          });
          const data = res?.data || {};
          if (typeof data.addedCount === 'number' || typeof data.skippedCount === 'number' || typeof data.failedCount === 'number') {
            result.added += Number(data.addedCount || 0);
            result.skippedCount += Number(data.skippedCount || 0);
            result.failedCount += Number(data.failedCount || 0);
          } else if (data.skipped) {
            result.skipped.push(data.duplicateInfo);
            result.skippedCount += 1;
          } else {
            result.added += 1;
          }
        } catch (error) {
          result.failed.push({
            link: item.label,
            error: error?.response?.data?.msg || error.message || t('nodes.page.messages.addFailed')
          });
          result.failedCount += 1;
        }
      }
      setNodeDialogOpen(false);
      setUploadedFiles([]);
      // 单条普通链接且全部成功时，仅显示简单提示
      if (payloads.length === 1 && !payloads[0].isBulk && result.added === 1 && result.skippedCount === 0 && result.failedCount === 0) {
        showMessage(t('nodes.page.messages.addSuccess'));
      } else {
        // 多条链接、配置文件导入或有跳过/失败时，弹出结果汇总面板
        setAddResult(result);
        setAddResultDialogOpen(true);
      }
      handleRefresh();
    } catch (error) {
      console.error(error);
      showMessage(error.message || t('nodes.page.messages.addFailed'), 'error');
    } finally {
      setSubmittingNode(false);
    }
  };

  // === 测速配置 ===
  const handleOpenSpeedTest = () => {
    // 跳转到节点检测策略页面
    navigate('/subscription/node-check');
  };

  const handleSpeedModeChange = (mode) => {
    const newUrl = mode === 'mihomo' ? SPEED_TEST_MIHOMO_OPTIONS[0].value : SPEED_TEST_TCP_OPTIONS[0].value;
    setSpeedTestForm({ ...speedTestForm, mode, url: newUrl });
  };

  const handleSubmitSpeedTest = async () => {
    // 原测速配置API已迁移到策略管理
    // 关闭旧对话框并打开策略管理抽屉
    setSpeedTestDialogOpen(false);
    setProfilesDrawerOpen(true);
    showMessage(t('nodes.page.messages.speedConfigMoved'), 'info');
  };

  const handleRunSpeedTest = async () => {
    try {
      await runSpeedTest();
      showMessage(t('nodes.page.messages.speedTaskStarted'));
    } catch (error) {
      console.error(error);
      showMessage(error.message || t('nodes.page.messages.speedTaskFailed'), 'error');
    }
  };

  const handleBatchSpeedTest = () => {
    if (selectedNodes.length === 0) {
      showMessage(t('nodes.page.messages.selectCheckRequired'), 'warning');
      return;
    }
    const ids = selectedNodes.map((node) => node.ID);
    isBatchProfileSelectRef.current = true;
    setProfileSelectNodeIds(ids);
    setProfileSelectOpen(true);
  };

  const handleSingleSpeedTest = useCallback((node) => {
    isBatchProfileSelectRef.current = false;
    setProfileSelectNodeIds([node.ID]);
    setProfileSelectOpen(true);
  }, []);

  const handleProfileSelectClose = useCallback(() => {
    setProfileSelectOpen(false);
    isBatchProfileSelectRef.current = false;
  }, []);

  const handleProfileSelectSuccess = useCallback(
    (message, severity = 'success') => {
      showMessage(message, severity);
      if (severity !== 'error' && isBatchProfileSelectRef.current) {
        setSelectedNodes([]);
        isBatchProfileSelectRef.current = false;
      }
    },
    [showMessage]
  );

  // 当前页选中统计（O(n)）
  const currentPageCount = filteredNodes.length;
  const currentPageSelectedCount = useMemo(() => {
    if (filteredNodes.length === 0 || selectedNodes.length === 0) return 0;
    const selectedIdSet = new Set(selectedNodes.map((n) => n.ID));
    let count = 0;
    for (const node of filteredNodes) {
      if (selectedIdSet.has(node.ID)) count += 1;
    }
    return count;
  }, [filteredNodes, selectedNodes]);

  // 全选 / 取消全选当前页（单页结果全量替换/清空，多页时保留其他页已选节点支持翻页累加）
  const handleSelectCurrentPage = useCallback((event) => {
    const checked = Boolean(event?.target?.checked);
    const pageNodes = filteredNodesRef.current;
    if (pageNodes.length === 0) return;

    const isSinglePage = totalItemsRef.current <= pageNodes.length;

    if (checked) {
      if (isSinglePage) {
        setSelectedNodes([...pageNodes]);
      } else {
        setSelectedNodes((prev) => {
          const existingIds = new Set(prev.map((n) => n.ID));
          const additions = pageNodes.filter((node) => !existingIds.has(node.ID));
          return additions.length > 0 ? [...prev, ...additions] : prev;
        });
      }
    } else if (isSinglePage) {
      setSelectedNodes([]);
    } else {
      const currentPageIds = new Set(pageNodes.map((node) => node.ID));
      setSelectedNodes((prev) => prev.filter((node) => !currentPageIds.has(node.ID)));
    }
  }, []);

  // 选择所有（获取符合当前筛选条件的所有节点ID）
  const handleSelectAll = useCallback(
    async (event) => {
      if (event.target.checked) {
        const currentFilterVersion = filterVersionRef.current;
        try {
          // 从后端获取所有符合筛选条件的节点ID
          const filters = getCurrentFilters();
          const params = {};
          if (filters.search) params.search = filters.search;
          if (filters.group) params.group = filters.group;
          if (filters.source) params.source = filters.source;
          if (filters.maxDelay) params.maxDelay = filters.maxDelay;
          if (filters.minSpeed) params.minSpeed = filters.minSpeed;
          if (filters.maxFraudScore) params.maxFraudScore = filters.maxFraudScore;
          if (filters.speedStatus) params.speedStatus = filters.speedStatus;
          if (filters.delayStatus) params.delayStatus = filters.delayStatus;
          if (filters.protocol) params.protocol = filters.protocol;
          if (filters.residentialType) params.residentialType = filters.residentialType;
          if (filters.ipType) params.ipType = filters.ipType;
          if (filters.qualityStatus) params.qualityStatus = filters.qualityStatus;
          if (filters.purityTiers && filters.purityTiers.length > 0) {
            params['purityTiers[]'] = filters.purityTiers;
          }
          if (filters.unlockRules?.some((rule) => rule.provider || rule.status || rule.keyword)) {
            params.unlockRules = buildUnlockRulesPayload(filters.unlockRules);
            params.unlockRuleMode = filters.unlockRuleMode || 'or';
          }
          if (filters.countries && filters.countries.length > 0) {
            params['countries[]'] = filters.countries;
          }
          if (filters.tags && filters.tags.length > 0) {
            params['tags[]'] = filters.tags.map((tag) => tag.name || tag);
          }
          if (filters.excludeTags && filters.excludeTags.length > 0) {
            params['excludeTags[]'] = filters.excludeTags.map((tag) => tag.name || tag);
          }

          const response = await getNodeIds(params);
          if (filterVersionRef.current !== currentFilterVersion) return;
          const allIds = response.data || [];

          // 将ID转换为节点对象（只包含ID，用于后续操作）
          const selectedObjs = allIds.map((id) => ({ ID: id }));
          setSelectedNodes(selectedObjs);
          showMessage(t('nodes.page.messages.selectedAll', { count: allIds.length }));
        } catch (error) {
          if (filterVersionRef.current !== currentFilterVersion) return;
          console.error('获取所有节点ID失败:', error);
          // 回退方案：只选择当前页
          setSelectedNodes([...filteredNodesRef.current]);
        }
      } else {
        setSelectedNodes([]);
      }
    },
    [getCurrentFilters, showMessage, t]
  );

  const handleClearSelection = useCallback(() => {
    setSelectedNodes([]);
  }, []);

  const handleSelectNode = useCallback((node) => {
    setSelectedNodes((prev) => {
      const isSelected = prev.some((n) => n.ID === node.ID);
      if (isSelected) {
        return prev.filter((n) => n.ID !== node.ID);
      }
      return [...prev, node];
    });
  }, []);

  const handleIPClick = useCallback((ip) => {
    setSelectedIP(ip);
    setIpDialogOpen(true);
  }, []);

  const handleViewDetails = useCallback((node) => {
    setDetailsNode(node);
    setDetailsPanelOpen(true);
  }, []);

  const handleCloseDetailsPanel = useCallback(() => {
    setDetailsPanelOpen(false);
    setDetailsNode(null);
  }, []);

  const resolveTagFilterOption = useCallback(
    (tagName) => {
      const matched = tagOptions.find((item) => item.name === tagName);
      if (matched) return matched;
      return { name: tagName, color: tagColorMap?.[tagName] };
    },
    [tagColorMap, tagOptions]
  );

  // 列表标签快捷包含切换（互斥清理排除标签）
  const handleQuickIncludeTag = useCallback(
    (tagName) => {
      if (!tagName) return;
      setTagFilter((prev) => {
        const exists = prev.some((item) => (item.name || item) === tagName);
        if (exists) {
          return prev.filter((item) => (item.name || item) !== tagName);
        }
        return [...prev, resolveTagFilterOption(tagName)];
      });
      setExcludeTagFilter((prev) => prev.filter((item) => (item.name || item) !== tagName));
    },
    [resolveTagFilterOption]
  );

  // 列表标签快捷排除切换（互斥清理包含标签）
  const handleQuickExcludeTag = useCallback(
    (tagName) => {
      if (!tagName) return;
      setExcludeTagFilter((prev) => {
        const exists = prev.some((item) => (item.name || item) === tagName);
        if (exists) {
          return prev.filter((item) => (item.name || item) !== tagName);
        }
        return [...prev, resolveTagFilterOption(tagName)];
      });
      setTagFilter((prev) => prev.filter((item) => (item.name || item) !== tagName));
    },
    [resolveTagFilterOption]
  );

  // 排序处理
  const handleSort = useCallback(
    (field) => {
      if (sortBy === field) {
        // 如果点击同一列，切换排序顺序或清除排序
        if (sortOrder === 'asc') {
          setSortOrder('desc');
        } else {
          setSortBy('');
          setSortOrder('asc');
        }
      } else {
        // 如果点击不同列，设置新的排序
        setSortBy(field);
        setSortOrder('asc');
      }
    },
    [sortBy, sortOrder]
  );

  // 列宽调整处理
  const handleColumnResize = useCallback((columnKey, newWidth) => {
    setColumnWidths((prev) => {
      const updated = { ...prev, [columnKey]: newWidth };
      try {
        localStorage.setItem('nodes_columnWidths', JSON.stringify(updated));
      } catch (error) {
        console.error('Failed to save column widths:', error);
      }
      return updated;
    });
  }, []);

  // 重置列宽
  const handleResetColumnWidths = useCallback(() => {
    setColumnWidths(DEFAULT_COLUMN_WIDTHS);
    try {
      localStorage.removeItem('nodes_columnWidths');
      showMessage(t('nodes.page.messages.columnWidthsReset'));
    } catch (error) {
      console.error('Failed to reset column widths:', error);
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  return (
    <MainCard
      title={t('nodes.page.title')}
      secondary={
        matchDownMd ? (
          <Tooltip title={t('nodes.page.actions.addMore')}>
            <Button variant="contained" startIcon={<AddIcon />} onClick={handleAddNode}>
              {t('common.add')}
            </Button>
          </Tooltip>
        ) : (
          <Stack direction="row" spacing={1}>
            <Button variant="contained" startIcon={<AddIcon />} onClick={handleAddNode}>
              {t('nodes.page.actions.addNode')}
            </Button>
            <Button variant="outlined" color="primary" startIcon={<FlightIcon />} onClick={() => navigate('/subscription/airports')}>
              {t('nodes.page.actions.airports')}
            </Button>
            <Button variant="outlined" color="info" startIcon={<SettingsIcon />} onClick={handleOpenSpeedTest}>
              {t('nodes.page.actions.checkSettings')}
            </Button>
            <Button variant="outlined" startIcon={<SpeedIcon />} onClick={handleBatchSpeedTest}>
              {t('nodes.page.actions.batchCheck')}
            </Button>
            <Button
              variant="outlined"
              color="secondary"
              startIcon={<TravelExploreIcon />}
              onClick={() => {
                setObservatoryInitialIp('');
                setObservatoryOpen(true);
              }}
            >
              {t('nodes.page.actions.ipObservatory')}
            </Button>
            <IconButton onClick={handleRefresh} disabled={loading}>
              <RefreshIcon
                sx={
                  loading
                    ? {
                        animation: 'spin 1s linear infinite',
                        '@keyframes spin': { from: { transform: 'rotate(0deg)' }, to: { transform: 'rotate(360deg)' } }
                      }
                    : {}
                }
              />
            </IconButton>
          </Stack>
        )
      }
    >
      {/* 任务进度显示 */}
      <TaskProgressPanel />

      {/* 移动端顶部额外按钮栏 */}
      {matchDownMd && (
        <Stack direction="row" spacing={1} sx={{ mb: 2, overflowX: 'auto', pb: 1 }} className="hide-scrollbar">
          <Button
            size="small"
            variant="outlined"
            color="primary"
            startIcon={<FlightIcon />}
            onClick={() => navigate('/subscription/airports')}
            sx={{ whiteSpace: 'nowrap' }}
          >
            {t('nodes.page.actions.airportsShort')}
          </Button>
          <Button
            size="small"
            variant="outlined"
            color="info"
            startIcon={<SettingsIcon />}
            onClick={handleOpenSpeedTest}
            sx={{ whiteSpace: 'nowrap' }}
          >
            {t('nodes.page.actions.checkSettings')}
          </Button>
          <Button size="small" variant="outlined" startIcon={<SpeedIcon />} onClick={handleBatchSpeedTest} sx={{ whiteSpace: 'nowrap' }}>
            {t('nodes.page.actions.batchCheck')}
          </Button>
          <Button
            size="small"
            variant="outlined"
            color="secondary"
            startIcon={<TravelExploreIcon />}
            onClick={() => {
              setObservatoryInitialIp('');
              setObservatoryOpen(true);
            }}
            sx={{ whiteSpace: 'nowrap' }}
          >
            {t('nodes.page.actions.ipObservatory')}
          </Button>
          <IconButton size="small" onClick={handleRefresh} disabled={loading}>
            <RefreshIcon
              sx={
                loading
                  ? {
                      animation: 'spin 1s linear infinite',
                      '@keyframes spin': { from: { transform: 'rotate(0deg)' }, to: { transform: 'rotate(360deg)' } }
                    }
                  : {}
              }
            />
          </IconButton>
        </Stack>
      )}

      <NodeFilters
        searchQuery={searchQuery}
        setSearchQuery={setSearchQuery}
        groupFilter={groupFilter}
        setGroupFilter={setGroupFilter}
        sourceFilter={sourceFilter}
        setSourceFilter={setSourceFilter}
        maxDelay={maxDelay}
        setMaxDelay={setMaxDelay}
        minSpeed={minSpeed}
        setMinSpeed={setMinSpeed}
        maxFraudScore={maxFraudScore}
        setMaxFraudScore={setMaxFraudScore}
        speedStatusFilter={speedStatusFilter}
        setSpeedStatusFilter={setSpeedStatusFilter}
        delayStatusFilter={delayStatusFilter}
        setDelayStatusFilter={setDelayStatusFilter}
        residentialType={residentialType}
        setResidentialType={setResidentialType}
        ipType={ipType}
        setIpType={setIpType}
        qualityStatus={qualityStatus}
        setQualityStatus={setQualityStatus}
        purityTiers={purityTiers}
        setPurityTiers={setPurityTiers}
        unlockRules={unlockRules}
        setUnlockRules={setUnlockRules}
        unlockRuleMode={unlockRuleMode}
        setUnlockRuleMode={setUnlockRuleMode}
        countryFilter={countryFilter}
        setCountryFilter={setCountryFilter}
        tagFilter={tagFilter}
        setTagFilter={setTagFilter}
        excludeTagFilter={excludeTagFilter}
        setExcludeTagFilter={setExcludeTagFilter}
        protocolFilter={protocolFilter}
        setProtocolFilter={setProtocolFilter}
        groupOptions={groupOptions}
        sourceOptions={sourceOptions}
        countryOptions={countryOptions}
        tagOptions={tagOptions}
        protocolOptions={protocolOptions}
        onReset={resetFilters}
      />

      {/* 批量操作 */}
      <BatchActions
        selectedCount={selectedNodes.length}
        totalCount={totalItems}
        currentPageCount={currentPageCount}
        currentPageSelectedCount={currentPageSelectedCount}
        onSelectCurrentPage={handleSelectCurrentPage}
        onSelectAll={handleSelectAll}
        onClearSelection={handleClearSelection}
        onDelete={handleBatchDelete}
        onGroup={handleBatchGroup}
        onSource={handleBatchSource}
        onCountry={handleBatchCountry}
        onDialerProxy={handleBatchDialerProxy}
        onExport={handleBatchExport}
        onTag={handleBatchTag}
        onRemoveTag={handleBatchRemoveTag}
      />

      {/* 桌面端表格工具栏 */}
      {!matchDownMd && (
        <Box sx={{ mb: 1, display: 'flex', justifyContent: 'flex-end' }}>
          <Button size="small" variant="text" onClick={handleResetColumnWidths}>
            {t('nodes.page.actions.resetColumnWidths')}
          </Button>
        </Box>
      )}

      {/* 节点列表 */}
      {matchDownMd ? (
        <NodeMobileList
          nodes={filteredNodes}
          page={page}
          rowsPerPage={rowsPerPage}
          selectedNodes={selectedNodes}
          tagColorMap={tagColorMap}
          protocolMeta={protocolMeta}
          onSelect={handleSelectNode}
          onIPClick={handleIPClick}
          onCopy={copyToClipboard}
          onQuickIncludeTag={handleQuickIncludeTag}
          onQuickExcludeTag={handleQuickExcludeTag}
          onViewDetails={handleViewDetails}
        />
      ) : (
        <NodeTable
          nodes={filteredNodes}
          page={page}
          rowsPerPage={rowsPerPage}
          selectedNodes={selectedNodes}
          currentPageSelectedCount={currentPageSelectedCount}
          sortBy={sortBy}
          sortOrder={sortOrder}
          tagColorMap={tagColorMap}
          protocolMeta={protocolMeta}
          columnWidths={columnWidths}
          onSelectCurrentPage={handleSelectCurrentPage}
          onSelect={handleSelectNode}
          onSort={handleSort}
          onSpeedTest={handleSingleSpeedTest}
          onCopy={copyToClipboard}
          onIPClick={handleIPClick}
          onEdit={handleEditNode}
          onDelete={handleDeleteNode}
          onQuickIncludeTag={handleQuickIncludeTag}
          onQuickExcludeTag={handleQuickExcludeTag}
          onViewDetails={handleViewDetails}
          onColumnResize={handleColumnResize}
          onOpenRawProtocol={handleOpenRawProtocol}
        />
      )}

      <Pagination
        page={page}
        pageSize={rowsPerPage}
        totalItems={totalItems}
        onPageChange={(e, newPage) => {
          setPage(newPage);
          // 触发数据重新加载
          fetchNodes({ ...getCurrentFilters(), page: newPage, pageSize: rowsPerPage });
        }}
        onPageSizeChange={(e) => {
          const newValue = parseInt(e.target.value, 10);
          localStorage.setItem('nodes_rowsPerPage', newValue);
          setPage(0);
          setRowsPerPage(newValue);
        }}
        pageSizeOptions={[10, 20, 50, 100]}
      />

      {/* 按需挂载对话框与抽屉：关闭时不挂载 17 组重量级 MUI 子树 */}
      {nodeDialogOpen && (
        <NodeDialog
          open={nodeDialogOpen}
          isEdit={isEditNode}
          nodeForm={nodeForm}
          setNodeForm={setNodeForm}
          uploadedFiles={uploadedFiles}
          setUploadedFiles={setUploadedFiles}
          submitting={submittingNode}
          groupOptions={groupOptions}
          proxyNodeOptions={proxyNodeOptions}
          loadingProxyNodes={loadingProxyNodes}
          tagOptions={tagOptions}
          onClose={handleCloseNodeDialog}
          onSubmit={handleSubmitNode}
          onFetchProxyNodes={fetchProxyNodes}
        />
      )}

      {speedTestDialogOpen && (
        <SpeedTestDialog
          open={speedTestDialogOpen}
          speedTestForm={speedTestForm}
          setSpeedTestForm={setSpeedTestForm}
          groupOptions={groupOptions}
          tagOptions={tagOptions}
          onClose={() => setSpeedTestDialogOpen(false)}
          onSubmit={handleSubmitSpeedTest}
          onRunSpeedTest={handleRunSpeedTest}
          onModeChange={handleSpeedModeChange}
        />
      )}

      {profilesDrawerOpen && (
        <NodeCheckProfilesDrawer
          open={profilesDrawerOpen}
          onClose={() => setProfilesDrawerOpen(false)}
          groupOptions={groupOptions}
          tagOptions={tagOptions}
          onMessage={showMessage}
        />
      )}

      {profileSelectOpen && (
        <ProfileSelectDialog
          open={profileSelectOpen}
          onClose={handleProfileSelectClose}
          nodeIds={profileSelectNodeIds}
          onSuccess={handleProfileSelectSuccess}
          onOpenSettings={() => setProfilesDrawerOpen(true)}
        />
      )}

      {batchGroupDialogOpen && (
        <BatchGroupDialog
          open={batchGroupDialogOpen}
          selectedCount={selectedNodes.length}
          value={batchGroupValue}
          setValue={setBatchGroupValue}
          groupOptions={groupOptions}
          onClose={() => setBatchGroupDialogOpen(false)}
          onSubmit={handleSubmitBatchGroup}
        />
      )}

      {batchDialerProxyDialogOpen && (
        <BatchDialerProxyDialog
          open={batchDialerProxyDialogOpen}
          selectedCount={selectedNodes.length}
          value={batchDialerProxyValue}
          setValue={setBatchDialerProxyValue}
          proxyNodeOptions={proxyNodeOptions}
          loadingProxyNodes={loadingProxyNodes}
          onClose={() => setBatchDialerProxyDialogOpen(false)}
          onSubmit={handleSubmitBatchDialerProxy}
        />
      )}

      {batchTagDialogOpen && (
        <BatchTagDialog
          open={batchTagDialogOpen}
          selectedCount={selectedNodes.length}
          value={batchTagValue}
          setValue={setBatchTagValue}
          tagOptions={tagOptions}
          onClose={() => setBatchTagDialogOpen(false)}
          onSubmit={handleSubmitBatchTag}
        />
      )}

      {batchRemoveTagDialogOpen && (
        <BatchRemoveTagDialog
          open={batchRemoveTagDialogOpen}
          selectedCount={selectedNodes.length}
          value={batchRemoveTagValue}
          setValue={setBatchRemoveTagValue}
          tagOptions={tagOptions}
          onClose={() => setBatchRemoveTagDialogOpen(false)}
          onSubmit={handleSubmitBatchRemoveTag}
        />
      )}

      {batchSourceDialogOpen && (
        <BatchSourceDialog
          open={batchSourceDialogOpen}
          selectedCount={selectedNodes.length}
          value={batchSourceValue}
          setValue={setBatchSourceValue}
          sourceOptions={sourceOptions}
          onClose={() => setBatchSourceDialogOpen(false)}
          onSubmit={handleSubmitBatchSource}
        />
      )}

      {batchCountryDialogOpen && (
        <BatchCountryDialog
          open={batchCountryDialogOpen}
          selectedCount={selectedNodes.length}
          value={batchCountryValue}
          setValue={setBatchCountryValue}
          countryOptions={countryOptions}
          onClose={() => setBatchCountryDialogOpen(false)}
          onSubmit={handleSubmitBatchCountry}
        />
      )}

      {ipDialogOpen && (
        <IPDetailsDialog open={ipDialogOpen} onClose={() => setIpDialogOpen(false)} ip={selectedIP} onCopy={copyToClipboard} />
      )}

      {detailsPanelOpen && detailsNode && (
        <NodeDetailsPanel
          open={detailsPanelOpen}
          node={detailsNode}
          tagColorMap={tagColorMap}
          protocolMeta={protocolMeta}
          onClose={handleCloseDetailsPanel}
          onSpeedTest={handleSingleSpeedTest}
          onCopy={copyToClipboard}
          onEdit={handleEditNode}
          onDelete={handleDeleteNode}
          onIPClick={handleIPClick}
          onNodeUpdate={(updatedNode) => {
            if (updatedNode) {
              setDetailsNode(updatedNode);
            }
            // 节点信息更新后刷新列表
            fetchNodes(getCurrentFilters());
          }}
          showMessage={showMessage}
          onOpenRawProtocol={handleOpenRawProtocol}
          onOpenPuritySettings={() => setPuritySettingsOpen(true)}
        />
      )}

      {observatoryOpen && (
        <IpObservatoryDialog
          open={observatoryOpen}
          initialIp={observatoryInitialIp}
          onClose={() => setObservatoryOpen(false)}
          onOpenSettings={() => setPuritySettingsOpen(true)}
          onNodesUpdated={() => fetchNodes(getCurrentFilters())}
          onCopy={copyToClipboard}
          showMessage={showMessage}
        />
      )}

      {puritySettingsOpen && (
        <PuritySettingsDrawer open={puritySettingsOpen} onClose={() => setPuritySettingsOpen(false)} showMessage={showMessage} />
      )}

      {rawProtocolDialogOpen && rawProtocolNode && (
        <NodeRawProtocolDialog
          open={rawProtocolDialogOpen}
          node={rawProtocolNode}
          protocolMeta={protocolMeta}
          onClose={handleCloseRawProtocol}
          onUpdate={handleRawProtocolUpdate}
          showMessage={showMessage}
        />
      )}

      {addResultDialogOpen && (
        <NodeAddResultDialog
          open={addResultDialogOpen}
          result={addResult}
          onClose={() => {
            setAddResultDialogOpen(false);
            setAddResult(null);
          }}
        />
      )}

      {/* 提示消息 */}
      <Snackbar
        open={snackbar.open}
        autoHideDuration={3000}
        onClose={() => setSnackbar((prev) => ({ ...prev, open: false }))}
        anchorOrigin={{ vertical: 'top', horizontal: 'center' }}
      >
        <Alert severity={snackbar.severity}>{snackbar.message}</Alert>
      </Snackbar>

      {confirmOpen && (
        <ConfirmDialog
          open={confirmOpen}
          title={confirmInfo.title}
          content={confirmInfo.content}
          onClose={handleConfirmClose}
          onConfirm={confirmInfo.action}
        />
      )}
    </MainCard>
  );
}
