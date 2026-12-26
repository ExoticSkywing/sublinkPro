import { memo, useMemo } from 'react';
import PropTypes from 'prop-types';

// material-ui
import { useTheme } from '@mui/material/styles';
import Stack from '@mui/material/Stack';
import Typography from '@mui/material/Typography';
import useResolvedColorScheme from 'hooks/useResolvedColorScheme';
import { useTranslation } from 'react-i18next';

// components
import NodeCard from './NodeCard';
import { getNodeThemeTokens } from '../nodeTheme';

/**
 * 移动端节点卡片列表
 */
const NodeMobileList = memo(function NodeMobileList({
  nodes,
  selectedNodes,
  tagColorMap,
  protocolMeta,
  onSelect,
  onIPClick,
  onCopy,
  onQuickIncludeTag,
  onQuickExcludeTag,
  onViewDetails
}) {
  const theme = useTheme();
  const { t } = useTranslation();
  const { isDark } = useResolvedColorScheme();
  const tokens = useMemo(() => getNodeThemeTokens(theme, isDark), [theme, isDark]);
  const selectedIdSet = useMemo(() => new Set(selectedNodes.map((n) => n.ID)), [selectedNodes]);
  // 后端分页：nodes 已经是当前页数据，无需客户端切片

  return (
    <Stack spacing={2}>
      {nodes.length === 0 && (
        <Typography variant="body2" color="text.secondary" align="center" sx={{ py: 3, color: tokens.secondaryText }}>
          {t('nodes.mobile.empty')}
        </Typography>
      )}
      {nodes.map((node) => (
        <NodeCard
          key={node.ID}
          node={node}
          isSelected={selectedIdSet.has(node.ID)}
          tagColorMap={tagColorMap}
          protocolMeta={protocolMeta}
          onSelect={onSelect}
          onIPClick={onIPClick}
          onCopy={onCopy}
          onQuickIncludeTag={onQuickIncludeTag}
          onQuickExcludeTag={onQuickExcludeTag}
          onViewDetails={onViewDetails}
        />
      ))}
    </Stack>
  );
});

NodeMobileList.propTypes = {
  nodes: PropTypes.array.isRequired,
  page: PropTypes.number,
  rowsPerPage: PropTypes.number,
  selectedNodes: PropTypes.array.isRequired,
  tagColorMap: PropTypes.object,
  protocolMeta: PropTypes.array,
  onSelect: PropTypes.func.isRequired,
  onIPClick: PropTypes.func,
  onCopy: PropTypes.func,
  onQuickIncludeTag: PropTypes.func,
  onQuickExcludeTag: PropTypes.func,
  onViewDetails: PropTypes.func.isRequired
};

export default NodeMobileList;
