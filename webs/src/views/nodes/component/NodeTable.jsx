import PropTypes from 'prop-types';
import { memo, useState, useEffect, useCallback, useMemo, useRef } from 'react';

// material-ui
import { alpha, useTheme } from '@mui/material/styles';
import Box from '@mui/material/Box';
import Checkbox from '@mui/material/Checkbox';
import Chip from '@mui/material/Chip';
import IconButton from '@mui/material/IconButton';
import Paper from '@mui/material/Paper';
import Stack from '@mui/material/Stack';
import Table from '@mui/material/Table';
import TableBody from '@mui/material/TableBody';
import TableCell from '@mui/material/TableCell';
import TableContainer from '@mui/material/TableContainer';
import TableHead from '@mui/material/TableHead';
import TableRow from '@mui/material/TableRow';
import TableSortLabel from '@mui/material/TableSortLabel';
import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';
import useResolvedColorScheme from 'hooks/useResolvedColorScheme';
import { useTranslation } from 'react-i18next';

// icons
import ContentCopyIcon from '@mui/icons-material/ContentCopy';
import DeleteIcon from '@mui/icons-material/Delete';
import EditIcon from '@mui/icons-material/Edit';
import LockOpenIcon from '@mui/icons-material/LockOpen';
import SpeedIcon from '@mui/icons-material/Speed';
import TuneIcon from '@mui/icons-material/Tune';

// project imports
import NodeProtocolChip from './NodeProtocolChip';
import PurityTierChip from './PurityTierChip';
import IpAttributeChip from './IpAttributeChip';
import LandingIpInline from './LandingIpInline';

// utils
import {
  formatDateTime,
  getCountryDisplay,
  getDelayDisplay,
  getFraudScoreDisplay,
  getIpTypeDisplay,
  getNodeUnlockSummaryDisplay,
  getQualityStatusDisplay,
  getResidentialDisplay,
  getSpeedDisplay
} from '../utils';
import { getNodeTagChipSx, getNodeThemeTokens } from '../nodeTheme';

/**
 * 列宽拖拽手柄（提升到组件外并 memo 化，避免表格重渲染时反复卸载重建 DOM）
 */
const ResizeHandle = memo(function ResizeHandle({ columnKey, isResizing, softBorder, primaryMain, onResizeStart }) {
  return (
    <Box
      sx={{
        position: 'absolute',
        right: -8, // 居中 16px 宽度的可点击区域
        top: 0,
        bottom: 0,
        width: 16, // 更宽的可点击区域
        cursor: 'col-resize',
        zIndex: 2,
        display: 'flex',
        alignItems: 'center',
        justifyContent: 'center',
        // 默认状态显示淡色分隔线
        '&::before': {
          content: '""',
          width: '2px',
          height: isResizing ? '100%' : '60%',
          bgcolor: isResizing ? 'primary.main' : softBorder,
          borderRadius: '1px',
          transition: isResizing ? 'none' : 'all 0.15s ease',
          boxShadow: isResizing ? `0 0 6px ${alpha(primaryMain, 0.5)}` : 'none'
        },
        '&:hover::before': {
          height: '80%',
          width: '3px',
          bgcolor: 'primary.main',
          boxShadow: `0 0 4px ${alpha(primaryMain, 0.3)}`
        },
        // hover 时提升 z-index 确保在最上层
        '&:hover': {
          zIndex: 3
        }
      }}
      onMouseDown={(e) => onResizeStart(e, columnKey)}
    />
  );
});

ResizeHandle.propTypes = {
  columnKey: PropTypes.string.isRequired,
  isResizing: PropTypes.bool.isRequired,
  softBorder: PropTypes.string.isRequired,
  primaryMain: PropTypes.string.isRequired,
  onResizeStart: PropTypes.func.isRequired
};

/**
 * 独立 memo 化表格行：勾选单个复选框时仅重渲染该行，其余 99 行跳过渲染
 */
const NodeTableRow = memo(function NodeTableRow({
  node,
  isSelected,
  remarkWidth,
  countryWidth,
  tagColorMap,
  protocolMeta,
  theme,
  themeTokens,
  isDark,
  t,
  rowSx,
  onSelect,
  onSpeedTest,
  onCopy,
  onIPClick,
  onEdit,
  onDelete,
  onQuickIncludeTag,
  onQuickExcludeTag,
  onViewDetails,
  onOpenRawProtocol
}) {
  const effectiveName = node.EffectiveName || node.Name || node.LinkName;
  const secondaryName = node.NameMode === 'remark' ? node.LinkName : node.Name;
  const showSecondaryName = secondaryName && secondaryName !== effectiveName;
  const countryDisplay = getCountryDisplay(node.LinkCountry, { unknownLabel: t('common.unknown') });
  const delayDisplay = getDelayDisplay(node.DelayTime, node.DelayStatus);
  const speedDisplay = getSpeedDisplay(node.Speed, node.SpeedStatus);
  const ipTypeDisplay = getIpTypeDisplay(node.IsBroadcast, node.QualityStatus, node.QualityFamily);
  const residentialDisplay = getResidentialDisplay(node.IsResidential, node.QualityStatus, node.QualityFamily);
  const fraudScoreDisplay = getFraudScoreDisplay(node.FraudScore, node.QualityStatus, node.QualityFamily);
  const qualityStatusDisplay = getQualityStatusDisplay(node.QualityStatus, node.QualityFamily);
  const unlockDisplay = getNodeUnlockSummaryDisplay(node, { limit: 2 });
  const isUntested =
    ipTypeDisplay.state === 'untested' && residentialDisplay.state === 'untested' && fraudScoreDisplay.state === 'untested';
  const shouldMergeQualityTags =
    node.QualityStatus !== 'success' &&
    ipTypeDisplay.label === residentialDisplay.label &&
    residentialDisplay.label === fraudScoreDisplay.label;

  return (
    <TableRow
      hover
      selected={isSelected}
      sx={rowSx}
      onClick={(e) => {
        // 点击复选框、操作按钮或直点标签时不触发详情
        if (e.target.closest('button') || e.target.closest('input[type="checkbox"]') || e.target.closest('[data-stop-row-click="true"]')) {
          return;
        }
        onViewDetails(node);
      }}
    >
      <TableCell padding="checkbox">
        <Checkbox checked={isSelected} onChange={() => onSelect(node)} />
      </TableCell>
      <TableCell
        sx={{
          width: remarkWidth,
          maxWidth: remarkWidth
        }}
      >
        <Tooltip title={effectiveName}>
          <Stack spacing={0.25} sx={{ width: '100%', minWidth: 0 }}>
            <Typography
              variant="body2"
              fontWeight="medium"
              sx={{
                display: 'block',
                overflow: 'hidden',
                textOverflow: 'ellipsis',
                whiteSpace: 'nowrap'
              }}
            >
              {effectiveName}
            </Typography>
            {showSecondaryName && (
              <Typography
                variant="caption"
                sx={{
                  display: 'block',
                  color: themeTokens.secondaryText,
                  overflow: 'hidden',
                  textOverflow: 'ellipsis',
                  whiteSpace: 'nowrap'
                }}
              >
                {node.NameMode === 'remark'
                  ? t('nodes.table.originalName', { name: secondaryName })
                  : t('nodes.table.remarkName', { name: secondaryName })}
              </Typography>
            )}
          </Stack>
        </Tooltip>
      </TableCell>
      <TableCell>
        <NodeProtocolChip link={node.Link} protocolMeta={protocolMeta} maxWidth="100%" themeTokens={themeTokens} isDark={isDark} t={t} />
      </TableCell>
      <TableCell>
        {node.Group ? (
          <Tooltip title={node.Group}>
            <Chip
              label={node.Group}
              color="warning"
              variant="outlined"
              size="small"
              sx={{ maxWidth: '100%', '& .MuiChip-label': { overflow: 'hidden', textOverflow: 'ellipsis' } }}
            />
          </Tooltip>
        ) : (
          <Typography variant="caption" color="text.secondary">
            {t('nodes.table.ungrouped')}
          </Typography>
        )}
      </TableCell>
      <TableCell>
        {node.Source ? (
          <Tooltip title={node.Source === 'manual' ? t('nodes.table.manualSource') : node.Source}>
            <Chip
              label={node.Source === 'manual' ? t('nodes.table.manualSource') : node.Source}
              color="info"
              variant="outlined"
              size="small"
              sx={{ maxWidth: '100%', '& .MuiChip-label': { overflow: 'hidden', textOverflow: 'ellipsis' } }}
            />
          </Tooltip>
        ) : (
          <Typography variant="caption" color="text.secondary">
            {t('nodes.table.manualSource')}
          </Typography>
        )}
      </TableCell>
      <TableCell>
        {node.Tags ? (
          <Box data-stop-row-click="true" sx={{ display: 'flex', gap: 0.375, flexWrap: 'wrap', width: '100%' }}>
            {node.Tags.split(',')
              .filter((tag) => tag.trim())
              .map((tag, idx) => {
                const tagName = tag.trim();
                const tagColor = tagColorMap?.[tagName] || themeTokens.palette.primary.main;
                const hasQuickActions = Boolean(onQuickIncludeTag || onQuickExcludeTag);
                const chip = (
                  <Chip
                    key={idx}
                    label={tagName}
                    size="small"
                    onClick={
                      onQuickIncludeTag
                        ? (e) => {
                            e.stopPropagation();
                            onQuickIncludeTag(tagName);
                          }
                        : undefined
                    }
                    onDelete={
                      onQuickExcludeTag
                        ? (e) => {
                            e.stopPropagation();
                            onQuickExcludeTag(tagName);
                          }
                        : undefined
                    }
                    sx={{
                      fontSize: '10px',
                      height: 20,
                      cursor: hasQuickActions ? 'pointer' : 'default',
                      ...getNodeTagChipSx(theme, themeTokens, tagColor, { deletable: Boolean(onQuickExcludeTag) }),
                      '& .MuiChip-deleteIcon': {
                        fontSize: 13,
                        mr: 0.35
                      }
                    }}
                  />
                );
                return hasQuickActions ? (
                  <Tooltip key={`tag-tip-${idx}`} title={t('nodes.table.tagQuickActionTooltip', { tag: tagName })} arrow enterDelay={250}>
                    {chip}
                  </Tooltip>
                ) : (
                  chip
                );
              })}
          </Box>
        ) : (
          <Typography variant="caption" color="text.secondary">
            -
          </Typography>
        )}
      </TableCell>
      <TableCell sx={{ maxWidth: countryWidth }}>
        <Stack spacing={0.35} alignItems="flex-start" sx={{ minWidth: 0, maxWidth: '100%' }}>
          <Chip
            label={countryDisplay.text}
            color={countryDisplay.isUnknown ? 'default' : 'secondary'}
            variant="outlined"
            size="small"
            sx={{ height: 22 }}
          />
          {node.LandingIP && <LandingIpInline ip={node.LandingIP} onIPClick={onIPClick} onCopy={onCopy} fontSize={10.5} />}
        </Stack>
      </TableCell>
      <TableCell>
        <Box sx={{ display: 'flex', flexDirection: 'column', minWidth: 0, alignItems: 'flex-start' }}>
          <Chip
            label={delayDisplay.label}
            color={delayDisplay.color}
            variant={delayDisplay.variant}
            size="small"
            sx={{ maxWidth: 'fit-content' }}
          />
          {node.LatencyCheckAt && (
            <Typography
              variant="caption"
              color="text.secondary"
              sx={{
                display: 'block',
                fontSize: '10px',
                mt: 0.25,
                lineHeight: 1.2,
                whiteSpace: 'nowrap',
                overflow: 'hidden',
                textOverflow: 'ellipsis'
              }}
            >
              {formatDateTime(node.LatencyCheckAt)}
            </Typography>
          )}
        </Box>
      </TableCell>
      <TableCell>
        <Box sx={{ display: 'flex', flexDirection: 'column', minWidth: 0, alignItems: 'flex-start' }}>
          <Chip
            label={speedDisplay.label}
            color={speedDisplay.color}
            variant={speedDisplay.variant}
            size="small"
            sx={{ maxWidth: 'fit-content' }}
          />
          {node.SpeedCheckAt && node.Speed > 0 && (
            <Typography
              variant="caption"
              color="text.secondary"
              sx={{
                display: 'block',
                fontSize: '10px',
                mt: 0.25,
                lineHeight: 1.2,
                whiteSpace: 'nowrap',
                overflow: 'hidden',
                textOverflow: 'ellipsis'
              }}
            >
              {formatDateTime(node.SpeedCheckAt)}
            </Typography>
          )}
        </Box>
      </TableCell>
      <TableCell>
        <Box sx={{ display: 'flex', gap: 0.375, flexWrap: 'wrap', minWidth: 0, maxWidth: '100%' }}>
          {isUntested ? (
            <Chip label={t('nodes.table.untested')} color="default" variant="outlined" size="small" />
          ) : shouldMergeQualityTags ? (
            qualityStatusDisplay.tooltip ? (
              <Tooltip title={qualityStatusDisplay.tooltip}>
                <Chip
                  label={qualityStatusDisplay.label}
                  color={qualityStatusDisplay.color}
                  variant={qualityStatusDisplay.variant}
                  size="small"
                />
              </Tooltip>
            ) : (
              <Chip
                label={qualityStatusDisplay.label}
                color={qualityStatusDisplay.color}
                variant={qualityStatusDisplay.variant}
                size="small"
              />
            )
          ) : (
            <>
              <PurityTierChip node={node} hideUntested isDark={isDark} t={t} />
              <IpAttributeChip
                kind={ipTypeDisplay.kind}
                label={ipTypeDisplay.label}
                color={ipTypeDisplay.color}
                variant={ipTypeDisplay.variant}
                tooltip={ipTypeDisplay.tooltip}
              />
              <IpAttributeChip
                kind={residentialDisplay.kind}
                label={residentialDisplay.label}
                color={residentialDisplay.color}
                variant={residentialDisplay.variant}
                tooltip={residentialDisplay.tooltip}
              />
              {fraudScoreDisplay.tooltip ? (
                <Tooltip title={fraudScoreDisplay.tooltip}>
                  <Chip
                    label={
                      node.QualityStatus === 'success' ? fraudScoreDisplay.label : fraudScoreDisplay.detailLabel || fraudScoreDisplay.label
                    }
                    color={fraudScoreDisplay.color}
                    variant={fraudScoreDisplay.variant}
                    size="small"
                    sx={fraudScoreDisplay.sx}
                  />
                </Tooltip>
              ) : (
                <Chip
                  label={
                    node.QualityStatus === 'success' ? fraudScoreDisplay.label : fraudScoreDisplay.detailLabel || fraudScoreDisplay.label
                  }
                  color={fraudScoreDisplay.color}
                  variant={fraudScoreDisplay.variant}
                  size="small"
                  sx={fraudScoreDisplay.sx}
                />
              )}
            </>
          )}
          {unlockDisplay?.compactItems.map((item) => {
            const chip = (
              <Chip
                key={`unlock-${item.provider}`}
                icon={<LockOpenIcon sx={{ fontSize: '12px !important' }} />}
                label={item.compactLabel}
                color={item.color}
                variant={item.variant}
                size="small"
              />
            );
            return item.tooltip ? (
              <Tooltip key={`unlock-tip-${item.provider}`} title={item.tooltip}>
                {chip}
              </Tooltip>
            ) : (
              chip
            );
          })}
          {unlockDisplay?.extraCount > 0 && <Chip label={`+${unlockDisplay.extraCount}`} color="default" variant="outlined" size="small" />}
        </Box>
      </TableCell>
      <TableCell align="right" className="actions-cell">
        <Tooltip title={t('nodes.table.speedTest')}>
          <IconButton size="small" onClick={() => onSpeedTest(node)}>
            <SpeedIcon fontSize="small" />
          </IconButton>
        </Tooltip>
        <Tooltip title={t('nodes.table.copyLink')}>
          <IconButton size="small" onClick={() => onCopy(node.Link)}>
            <ContentCopyIcon fontSize="small" />
          </IconButton>
        </Tooltip>
        <Tooltip title={t('nodes.table.editProtocol')}>
          <IconButton
            size="small"
            onClick={(e) => {
              e.stopPropagation();
              onOpenRawProtocol?.(node);
            }}
          >
            <TuneIcon fontSize="small" />
          </IconButton>
        </Tooltip>
        <Tooltip title={t('nodes.table.edit')}>
          <IconButton size="small" onClick={() => onEdit(node)}>
            <EditIcon fontSize="small" />
          </IconButton>
        </Tooltip>
        <Tooltip title={t('nodes.table.delete')}>
          <IconButton size="small" color="error" onClick={() => onDelete(node)}>
            <DeleteIcon fontSize="small" />
          </IconButton>
        </Tooltip>
      </TableCell>
    </TableRow>
  );
});

NodeTableRow.propTypes = {
  node: PropTypes.object.isRequired,
  isSelected: PropTypes.bool.isRequired,
  remarkWidth: PropTypes.number,
  countryWidth: PropTypes.number,
  tagColorMap: PropTypes.object,
  protocolMeta: PropTypes.array,
  theme: PropTypes.object.isRequired,
  themeTokens: PropTypes.object.isRequired,
  isDark: PropTypes.bool.isRequired,
  t: PropTypes.func.isRequired,
  rowSx: PropTypes.object.isRequired,
  onSelect: PropTypes.func.isRequired,
  onSpeedTest: PropTypes.func.isRequired,
  onCopy: PropTypes.func.isRequired,
  onIPClick: PropTypes.func,
  onEdit: PropTypes.func.isRequired,
  onDelete: PropTypes.func.isRequired,
  onQuickIncludeTag: PropTypes.func,
  onQuickExcludeTag: PropTypes.func,
  onViewDetails: PropTypes.func.isRequired,
  onOpenRawProtocol: PropTypes.func
};

/**
 * 桌面端节点表格（精简版）
 * 只显示核心信息，详细信息通过详情面板查看
 */
const NodeTable = memo(function NodeTable({
  nodes,
  selectedNodes,
  currentPageSelectedCount,
  sortBy,
  sortOrder,
  tagColorMap,
  protocolMeta,
  columnWidths,
  onSelectCurrentPage,
  onSelect,
  onSort,
  onSpeedTest,
  onCopy,
  onIPClick,
  onEdit,
  onDelete,
  onQuickIncludeTag,
  onQuickExcludeTag,
  onViewDetails,
  onColumnResize,
  onOpenRawProtocol
}) {
  const theme = useTheme();
  const { t } = useTranslation();
  const { isDark } = useResolvedColorScheme();
  const tokens = useMemo(() => getNodeThemeTokens(theme, isDark), [theme, isDark]);
  const selectedIdSet = useMemo(() => new Set(selectedNodes.map((n) => n.ID)), [selectedNodes]);
  const pageCount = nodes.length;
  const pageSelectedCount = useMemo(() => {
    if (typeof currentPageSelectedCount === 'number') return currentPageSelectedCount;
    let count = 0;
    for (const node of nodes) {
      if (selectedIdSet.has(node.ID)) count += 1;
    }
    return count;
  }, [currentPageSelectedCount, nodes, selectedIdSet]);
  const isPageAllSelected = pageCount > 0 && pageSelectedCount >= pageCount;
  const isPageIndeterminate = pageSelectedCount > 0 && pageSelectedCount < pageCount;
  const pageSelectTooltip = t(isPageAllSelected ? 'nodes.batch.deselectCurrentPageTooltip' : 'nodes.batch.selectCurrentPageTooltip');
  const actionColumnSurface = tokens.palette.background.paper;
  const rowHoverSurface = tokens.isDark ? tokens.palette.dark.dark : tokens.palette.grey[50];
  const rowSelectedSurface = tokens.isDark ? tokens.palette.dark.main : tokens.palette.primary.light;
  const rowSelectedHoverSurface = rowSelectedSurface;

  // 预计算选中 / 未选中两套行样式，避免 100 行每次渲染重新创建 sx 对象
  const unselectedRowSx = useMemo(
    () => ({
      bgcolor: 'transparent',
      cursor: 'pointer',
      transition: 'background-color 0.2s ease',
      '&:hover': {
        bgcolor: rowHoverSurface
      },
      '& .MuiTableCell-root.actions-cell': {
        backgroundColor: actionColumnSurface
      },
      '&:hover .MuiTableCell-root.actions-cell': {
        backgroundColor: rowHoverSurface
      },
      '& td, & .MuiTableCell-root': {
        borderBottomColor: tokens.softBorder
      }
    }),
    [actionColumnSurface, rowHoverSurface, tokens.softBorder]
  );

  const selectedRowSx = useMemo(
    () => ({
      bgcolor: rowSelectedSurface,
      cursor: 'pointer',
      transition: 'background-color 0.2s ease',
      '&:hover': {
        bgcolor: rowSelectedHoverSurface
      },
      '& .MuiTableCell-root.actions-cell': {
        backgroundColor: rowSelectedSurface
      },
      '&:hover .MuiTableCell-root.actions-cell': {
        backgroundColor: rowSelectedHoverSurface
      },
      '& td, & .MuiTableCell-root': {
        borderBottomColor: tokens.softBorder
      }
    }),
    [rowSelectedHoverSurface, rowSelectedSurface, tokens.softBorder]
  );

  // 列宽调整状态：拖拽期间通过 DOM ref.style.transform 驱动幽灵线，零 React 重渲染
  const [resizingColumnKey, setResizingColumnKey] = useState(null);
  const tableContainerRef = useRef(null);
  const ghostLineRef = useRef(null);
  const resizeStateRef = useRef(null);
  const rafRef = useRef(null);
  const columnWidthsRef = useRef(columnWidths);
  columnWidthsRef.current = columnWidths;

  // 开始调整列宽
  const handleResizeStart = useCallback((e, columnKey) => {
    e.preventDefault();
    e.stopPropagation();

    const tableRect = tableContainerRef.current?.getBoundingClientRect();
    const tableTop = tableRect?.top || 0;
    const tableBottom = tableRect?.bottom || window.innerHeight;
    const startWidth = columnWidthsRef.current[columnKey];

    resizeStateRef.current = {
      columnKey,
      startX: e.clientX,
      startWidth,
      newWidth: startWidth
    };

    if (ghostLineRef.current) {
      ghostLineRef.current.style.top = `${tableTop}px`;
      ghostLineRef.current.style.height = `${Math.max(0, tableBottom - tableTop)}px`;
      ghostLineRef.current.style.transform = `translate3d(${e.clientX}px, 0, 0)`;
      ghostLineRef.current.style.display = 'block';
    }

    setResizingColumnKey(columnKey);
  }, []);

  // 处理鼠标移动和释放（仅在拖拽起止各触发一次 React 状态切换，移动过程纯 DOM 变换）
  useEffect(() => {
    if (!resizingColumnKey) return undefined;
    const ghostLineEl = ghostLineRef.current;

    const handleMouseMove = (e) => {
      const clientX = e.clientX;
      if (rafRef.current) {
        cancelAnimationFrame(rafRef.current);
      }

      rafRef.current = requestAnimationFrame(() => {
        rafRef.current = null;
        const state = resizeStateRef.current;
        if (!state) return;

        const delta = clientX - state.startX;
        const newWidth = Math.max(60, state.startWidth + delta);
        state.newWidth = newWidth;

        const ghostX = state.startX + Math.max(60 - state.startWidth, delta);
        if (ghostLineEl) {
          ghostLineEl.style.transform = `translate3d(${ghostX}px, 0, 0)`;
        }
      });
    };

    const handleMouseUp = () => {
      if (rafRef.current) {
        cancelAnimationFrame(rafRef.current);
        rafRef.current = null;
      }

      if (ghostLineEl) {
        ghostLineEl.style.display = 'none';
      }

      const state = resizeStateRef.current;
      resizeStateRef.current = null;

      if (state && state.newWidth !== state.startWidth) {
        onColumnResize(state.columnKey, state.newWidth);
      }

      setResizingColumnKey(null);
    };

    document.addEventListener('mousemove', handleMouseMove);
    document.addEventListener('mouseup', handleMouseUp);
    document.body.style.cursor = 'col-resize';
    document.body.style.userSelect = 'none';

    return () => {
      document.removeEventListener('mousemove', handleMouseMove);
      document.removeEventListener('mouseup', handleMouseUp);
      document.body.style.cursor = '';
      document.body.style.userSelect = '';
      if (rafRef.current) {
        cancelAnimationFrame(rafRef.current);
        rafRef.current = null;
      }
      if (ghostLineEl) {
        ghostLineEl.style.display = 'none';
      }
    };
  }, [resizingColumnKey, onColumnResize]);

  return (
    <>
      {/* Ghost line - 通过 ref.style.transform 直接定位，避免 60fps React 重渲染 */}
      <Box
        ref={ghostLineRef}
        sx={{
          position: 'fixed',
          left: 0,
          top: 0,
          height: 0,
          width: '2px',
          display: 'none',
          willChange: 'transform',
          bgcolor: theme.palette.primary.main,
          opacity: 0.8,
          zIndex: 9999,
          pointerEvents: 'none',
          boxShadow: `0 0 8px ${alpha(theme.palette.primary.main, 0.6)}`
        }}
      />

      <TableContainer
        ref={tableContainerRef}
        component={Paper}
        sx={{
          bgcolor: tokens.cardSurface,
          backgroundImage: 'none',
          border: '1px solid',
          borderColor: tokens.softBorder,
          boxShadow: tokens.isDark
            ? `0 12px 24px ${alpha(theme.palette.common.black, 0.16)}, inset 0 1px 0 ${alpha(theme.palette.common.white, 0.03)}`
            : `0 6px 18px ${alpha(theme.palette.common.black, 0.06)}`,
          borderRadius: 2.5,
          width: '100%',
          overflowX: 'auto',
          overflowY: 'hidden'
        }}
      >
        <Table
          size="small"
          sx={{
            tableLayout: 'auto',
            width: '100%',
            minWidth: 900,
            '& .MuiTableCell-root': {
              px: 0.75,
              py: 0.75,
              whiteSpace: 'nowrap',
              verticalAlign: 'middle',
              overflow: 'hidden',
              textOverflow: 'ellipsis'
            },
            '& .MuiTableCell-root.actions-cell': {
              overflow: 'visible',
              position: 'sticky',
              right: 0,
              bgcolor: actionColumnSurface,
              backgroundImage: 'none',
              zIndex: 1,
              boxShadow: `-2px 0 4px ${alpha(tokens.isDark ? theme.palette.common.black : theme.palette.common.black, 0.08)}`
            },
            '& .MuiTableCell-paddingCheckbox': { px: 0.5, py: 0.5, verticalAlign: 'middle', width: 48 },
            '& .MuiTableCell-paddingCheckbox .MuiCheckbox-root': { p: 0.5, display: 'flex', alignItems: 'center' },
            '& .MuiChip-root': { height: 22 },
            '& .MuiChip-label': { px: 0.75 },
            '& .MuiIconButton-root': { p: 0.5 }
          }}
        >
          <TableHead
            sx={{
              bgcolor: tokens.cardSurface,
              '& .MuiTableCell-root': {
                color: tokens.primaryText,
                fontWeight: 600,
                fontSize: '0.75rem',
                borderBottomColor: tokens.softBorder
              }
            }}
          >
            <TableRow>
              <TableCell padding="checkbox" sx={{ position: 'relative' }}>
                <Tooltip title={pageSelectTooltip} arrow placement="top">
                  <span>
                    <Checkbox
                      checked={isPageAllSelected}
                      indeterminate={isPageIndeterminate}
                      disabled={pageCount === 0}
                      onChange={(e) => onSelectCurrentPage?.(e)}
                      slotProps={{ input: { 'aria-label': pageSelectTooltip } }}
                    />
                  </span>
                </Tooltip>
              </TableCell>
              <TableCell
                sx={{
                  width: columnWidths.remark,
                  maxWidth: columnWidths.remark,
                  minWidth: 60,
                  position: 'relative',
                  bgcolor: resizingColumnKey === 'remark' ? alpha(theme.palette.primary.main, 0.08) : 'transparent',
                  transition: 'background-color 0.15s ease'
                }}
              >
                <TableSortLabel active={sortBy === 'name'} direction={sortBy === 'name' ? sortOrder : 'asc'} onClick={() => onSort('name')}>
                  {t('nodes.table.remark')}
                </TableSortLabel>
                <ResizeHandle
                  columnKey="remark"
                  isResizing={resizingColumnKey === 'remark'}
                  softBorder={tokens.softBorder}
                  primaryMain={theme.palette.primary.main}
                  onResizeStart={handleResizeStart}
                />
              </TableCell>
              <TableCell
                sx={{
                  width: columnWidths.protocol,
                  minWidth: 60,
                  whiteSpace: 'nowrap',
                  position: 'relative',
                  bgcolor: resizingColumnKey === 'protocol' ? alpha(theme.palette.primary.main, 0.08) : 'transparent',
                  transition: 'background-color 0.15s ease'
                }}
              >
                <TableSortLabel
                  active={sortBy === 'protocol'}
                  direction={sortBy === 'protocol' ? sortOrder : 'asc'}
                  onClick={() => onSort('protocol')}
                >
                  {t('nodes.table.protocol')}
                </TableSortLabel>
                <ResizeHandle
                  columnKey="protocol"
                  isResizing={resizingColumnKey === 'protocol'}
                  softBorder={tokens.softBorder}
                  primaryMain={theme.palette.primary.main}
                  onResizeStart={handleResizeStart}
                />
              </TableCell>
              <TableCell
                sx={{
                  width: columnWidths.group,
                  minWidth: 60,
                  position: 'relative',
                  bgcolor: resizingColumnKey === 'group' ? alpha(theme.palette.primary.main, 0.08) : 'transparent',
                  transition: 'background-color 0.15s ease'
                }}
              >
                <TableSortLabel
                  active={sortBy === 'group'}
                  direction={sortBy === 'group' ? sortOrder : 'asc'}
                  onClick={() => onSort('group')}
                >
                  {t('nodes.table.group')}
                </TableSortLabel>
                <ResizeHandle
                  columnKey="group"
                  isResizing={resizingColumnKey === 'group'}
                  softBorder={tokens.softBorder}
                  primaryMain={theme.palette.primary.main}
                  onResizeStart={handleResizeStart}
                />
              </TableCell>
              <TableCell
                sx={{
                  width: columnWidths.source,
                  minWidth: 60,
                  position: 'relative',
                  bgcolor: resizingColumnKey === 'source' ? alpha(theme.palette.primary.main, 0.08) : 'transparent',
                  transition: 'background-color 0.15s ease'
                }}
              >
                <TableSortLabel
                  active={sortBy === 'source'}
                  direction={sortBy === 'source' ? sortOrder : 'asc'}
                  onClick={() => onSort('source')}
                >
                  {t('nodes.table.source')}
                </TableSortLabel>
                <ResizeHandle
                  columnKey="source"
                  isResizing={resizingColumnKey === 'source'}
                  softBorder={tokens.softBorder}
                  primaryMain={theme.palette.primary.main}
                  onResizeStart={handleResizeStart}
                />
              </TableCell>
              <TableCell
                sx={{
                  width: columnWidths.tags,
                  minWidth: 60,
                  whiteSpace: 'nowrap',
                  position: 'relative',
                  bgcolor: resizingColumnKey === 'tags' ? alpha(theme.palette.primary.main, 0.08) : 'transparent',
                  transition: 'background-color 0.15s ease'
                }}
              >
                {t('nodes.table.tags')}
                <ResizeHandle
                  columnKey="tags"
                  isResizing={resizingColumnKey === 'tags'}
                  softBorder={tokens.softBorder}
                  primaryMain={theme.palette.primary.main}
                  onResizeStart={handleResizeStart}
                />
              </TableCell>
              <TableCell
                sx={{
                  width: columnWidths.country,
                  minWidth: 136,
                  whiteSpace: 'nowrap',
                  position: 'relative',
                  bgcolor: resizingColumnKey === 'country' ? alpha(theme.palette.primary.main, 0.08) : 'transparent',
                  transition: 'background-color 0.15s ease'
                }}
              >
                <TableSortLabel
                  active={sortBy === 'country'}
                  direction={sortBy === 'country' ? sortOrder : 'asc'}
                  onClick={() => onSort('country')}
                >
                  {t('nodes.table.country')}
                </TableSortLabel>
                <ResizeHandle
                  columnKey="country"
                  isResizing={resizingColumnKey === 'country'}
                  softBorder={tokens.softBorder}
                  primaryMain={theme.palette.primary.main}
                  onResizeStart={handleResizeStart}
                />
              </TableCell>
              <TableCell
                sx={{
                  width: columnWidths.delay,
                  minWidth: 60,
                  position: 'relative',
                  bgcolor: resizingColumnKey === 'delay' ? alpha(theme.palette.primary.main, 0.08) : 'transparent',
                  transition: 'background-color 0.15s ease'
                }}
                sortDirection={sortBy === 'delay' ? sortOrder : false}
              >
                <TableSortLabel
                  active={sortBy === 'delay'}
                  direction={sortBy === 'delay' ? sortOrder : 'asc'}
                  onClick={() => onSort('delay')}
                >
                  {t('nodes.table.delay')}
                </TableSortLabel>
                <ResizeHandle
                  columnKey="delay"
                  isResizing={resizingColumnKey === 'delay'}
                  softBorder={tokens.softBorder}
                  primaryMain={theme.palette.primary.main}
                  onResizeStart={handleResizeStart}
                />
              </TableCell>
              <TableCell
                sx={{
                  width: columnWidths.speed,
                  minWidth: 60,
                  position: 'relative',
                  bgcolor: resizingColumnKey === 'speed' ? alpha(theme.palette.primary.main, 0.08) : 'transparent',
                  transition: 'background-color 0.15s ease'
                }}
                sortDirection={sortBy === 'speed' ? sortOrder : false}
              >
                <TableSortLabel
                  active={sortBy === 'speed'}
                  direction={sortBy === 'speed' ? sortOrder : 'asc'}
                  onClick={() => onSort('speed')}
                >
                  {t('nodes.table.speed')}
                </TableSortLabel>
                <ResizeHandle
                  columnKey="speed"
                  isResizing={resizingColumnKey === 'speed'}
                  softBorder={tokens.softBorder}
                  primaryMain={theme.palette.primary.main}
                  onResizeStart={handleResizeStart}
                />
              </TableCell>
              <TableCell
                sx={{
                  width: columnWidths.ipFeatures,
                  minWidth: 60,
                  whiteSpace: 'nowrap',
                  position: 'relative',
                  bgcolor: resizingColumnKey === 'ipFeatures' ? alpha(theme.palette.primary.main, 0.08) : 'transparent',
                  transition: 'background-color 0.15s ease'
                }}
                sortDirection={sortBy === 'purity' ? sortOrder : false}
              >
                <Tooltip title={t('nodes.table.puritySortTooltip')} arrow enterDelay={300}>
                  <TableSortLabel
                    active={sortBy === 'purity'}
                    direction={sortBy === 'purity' ? sortOrder : 'asc'}
                    onClick={() => onSort('purity')}
                  >
                    {t('nodes.table.ipFeatures')}
                  </TableSortLabel>
                </Tooltip>
                <ResizeHandle
                  columnKey="ipFeatures"
                  isResizing={resizingColumnKey === 'ipFeatures'}
                  softBorder={tokens.softBorder}
                  primaryMain={theme.palette.primary.main}
                  onResizeStart={handleResizeStart}
                />
              </TableCell>
              <TableCell align="right" className="actions-cell" sx={{ width: 140, minWidth: 140, pr: 0.5 }}>
                {t('nodes.table.actions')}
              </TableCell>
            </TableRow>
          </TableHead>
          <TableBody>
            {nodes.map((node) => {
              const rowSelected = selectedIdSet.has(node.ID);
              return (
                <NodeTableRow
                  key={node.ID}
                  node={node}
                  isSelected={rowSelected}
                  remarkWidth={columnWidths.remark}
                  countryWidth={columnWidths.country}
                  tagColorMap={tagColorMap}
                  protocolMeta={protocolMeta}
                  theme={theme}
                  themeTokens={tokens}
                  isDark={isDark}
                  t={t}
                  rowSx={rowSelected ? selectedRowSx : unselectedRowSx}
                  onSelect={onSelect}
                  onSpeedTest={onSpeedTest}
                  onCopy={onCopy}
                  onIPClick={onIPClick}
                  onEdit={onEdit}
                  onDelete={onDelete}
                  onQuickIncludeTag={onQuickIncludeTag}
                  onQuickExcludeTag={onQuickExcludeTag}
                  onViewDetails={onViewDetails}
                  onOpenRawProtocol={onOpenRawProtocol}
                />
              );
            })}
          </TableBody>
        </Table>
      </TableContainer>
    </>
  );
});

NodeTable.propTypes = {
  nodes: PropTypes.array.isRequired,
  selectedNodes: PropTypes.array.isRequired,
  currentPageSelectedCount: PropTypes.number,
  sortBy: PropTypes.string.isRequired,
  sortOrder: PropTypes.string.isRequired,
  tagColorMap: PropTypes.object,
  protocolMeta: PropTypes.array,
  columnWidths: PropTypes.object.isRequired,
  onSelectCurrentPage: PropTypes.func,
  onSelect: PropTypes.func.isRequired,
  onSort: PropTypes.func.isRequired,
  onSpeedTest: PropTypes.func.isRequired,
  onCopy: PropTypes.func.isRequired,
  onIPClick: PropTypes.func,
  onEdit: PropTypes.func.isRequired,
  onDelete: PropTypes.func.isRequired,
  onQuickIncludeTag: PropTypes.func,
  onQuickExcludeTag: PropTypes.func,
  onViewDetails: PropTypes.func.isRequired,
  onColumnResize: PropTypes.func.isRequired,
  onOpenRawProtocol: PropTypes.func
};

export default NodeTable;
