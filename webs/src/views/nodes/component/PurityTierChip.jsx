import PropTypes from 'prop-types';
import { memo, useMemo } from 'react';
import { useTranslation } from 'react-i18next';
import Box from '@mui/material/Box';
import Chip from '@mui/material/Chip';
import Stack from '@mui/material/Stack';
import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';
import useResolvedColorScheme from 'hooks/useResolvedColorScheme';
import { withAlpha } from 'utils/colorUtils';
import { formatPuritySourceLabel, getPurityTierMeta, normalizePurityTier, parsePurityDetail, resolveNodePurityTier } from '../utils';

/**
 * 懒加载 Tooltip 内容：仅在鼠标悬停、MUI Popper 挂载时才构建内部排版和解析详情
 * 列表视图省略 PurityDetail 时，自动降级为简洁的档位/评分/点击查看详情摘要。
 */
const PurityTierTooltipContent = memo(function PurityTierTooltipContent({ meta, isUntested, resolvedScore, rawDetail }) {
  const { t, i18n } = useTranslation();
  const parsedDetail = useMemo(() => parsePurityDetail(rawDetail), [rawDetail]);
  const hasScore = !isUntested && resolvedScore >= 0;

  const sourcesList = Array.isArray(parsedDetail?.sources)
    ? parsedDetail.sources.map((src) => formatPuritySourceLabel(src)).filter(Boolean)
    : [];
  const sourceCount =
    typeof parsedDetail?.sourceCount === 'number' && parsedDetail.sourceCount > 0 ? parsedDetail.sourceCount : sourcesList.length;
  const cleanScore =
    typeof parsedDetail?.cleanScore === 'number' && !Number.isNaN(parsedDetail.cleanScore) ? Math.round(parsedDetail.cleanScore) : null;
  const blacklistHits = typeof parsedDetail?.blacklistHits === 'number' ? parsedDetail.blacklistHits : null;
  const isZh = (i18n.resolvedLanguage || i18n.language || '').toLowerCase().startsWith('zh');

  return (
    <Stack spacing={0.5} sx={{ py: 0.25, maxWidth: 260 }}>
      <Typography variant="caption" sx={{ fontWeight: 700, color: 'inherit' }}>
        {t(meta.labelKey, meta.label)}
      </Typography>
      <Typography variant="caption" sx={{ opacity: 0.9, color: 'inherit', lineHeight: 1.4 }}>
        {t(meta.descKey)}
      </Typography>
      {cleanScore !== null && (
        <Typography variant="caption" sx={{ opacity: 0.94, color: 'inherit', fontWeight: 600 }}>
          {t('nodes.purity.tooltip.cleanScore', { score: cleanScore })}
        </Typography>
      )}
      {hasScore && (
        <Typography variant="caption" sx={{ opacity: 0.92, color: 'inherit' }}>
          {t('nodes.purity.tooltip.score', { score: resolvedScore })}
        </Typography>
      )}
      {sourcesList.length > 0 && sourcesList.length <= 6 ? (
        <Typography variant="caption" sx={{ opacity: 0.88, color: 'inherit' }}>
          {t('nodes.purity.tooltip.sources', { sources: sourcesList.join(' / ') })}
        </Typography>
      ) : (
        sourceCount > 0 && (
          <Typography variant="caption" sx={{ opacity: 0.88, color: 'inherit' }}>
            {t('nodes.purity.tooltip.sourceCount', { count: sourceCount })}
          </Typography>
        )
      )}
      {blacklistHits !== null && (
        <Typography
          variant="caption"
          sx={{
            fontWeight: blacklistHits > 0 ? 700 : 500,
            color: blacklistHits > 0 ? '#fca5a5' : 'inherit',
            opacity: blacklistHits > 0 ? 1 : 0.88
          }}
        >
          {t('nodes.purity.tooltip.blacklistHits', { count: blacklistHits })}
        </Typography>
      )}
      {parsedDetail?.fromCache && (
        <Typography variant="caption" sx={{ opacity: 0.78, color: 'inherit' }}>
          {t('nodes.purity.tooltip.fromCache')}
        </Typography>
      )}
      {!isUntested && !parsedDetail && (
        <Typography variant="caption" sx={{ opacity: 0.78, color: 'inherit' }}>
          {t('nodes.purity.tooltip.clickForDetails', isZh ? '点击查看完整多源纯净度详情' : 'Click node for full purity report')}
        </Typography>
      )}
    </Stack>
  );
});

PurityTierTooltipContent.propTypes = {
  meta: PropTypes.object.isRequired,
  isUntested: PropTypes.bool.isRequired,
  resolvedScore: PropTypes.number.isRequired,
  rawDetail: PropTypes.oneOfType([PropTypes.string, PropTypes.object])
};

const PurityTierChipView = memo(function PurityTierChipView({
  node = null,
  tier,
  score,
  detail,
  size = 'small',
  compact = false,
  showScore = true,
  hideUntested = false,
  sx,
  isDark,
  t
}) {
  const resolvedTier = tier !== undefined && tier !== null ? normalizePurityTier(tier) : resolveNodePurityTier(node);

  if (hideUntested && resolvedTier === 'untested') {
    return null;
  }

  const rawDetail = detail !== undefined ? detail : node?.PurityDetail;
  const candidate = score !== undefined ? score : node?.PurityScore;
  let resolvedScore = -1;
  if (typeof candidate === 'number' && !Number.isNaN(candidate) && candidate >= 0) {
    resolvedScore = Math.round(candidate);
  } else if (rawDetail) {
    const parsed = parsePurityDetail(rawDetail);
    if (typeof parsed?.score === 'number' && !Number.isNaN(parsed.score) && parsed.score >= 0) {
      resolvedScore = Math.round(parsed.score);
    }
  }

  const meta = getPurityTierMeta(resolvedTier);
  const accentColor = isDark ? meta.darkColor : meta.color;
  const isUntested = resolvedTier === 'untested';
  const hasScore = !isUntested && resolvedScore >= 0;

  const chipLabel = isUntested
    ? compact
      ? '-'
      : t(meta.shortLabelKey, meta.label)
    : showScore && hasScore
      ? `${resolvedTier} · ${resolvedScore}`
      : resolvedTier;

  const chipSx = [
    {
      fontWeight: 700,
      letterSpacing: '0.02em',
      color: accentColor,
      bgcolor: withAlpha(accentColor, isDark ? (isUntested ? 0.14 : 0.18) : isUntested ? 0.08 : 0.11),
      border: '1px solid',
      borderColor: withAlpha(accentColor, isDark ? (isUntested ? 0.3 : 0.45) : isUntested ? 0.28 : 0.36),
      ...(compact
        ? {
            height: 18,
            fontSize: 10,
            borderRadius: 1,
            '& .MuiChip-label': {
              px: 0.65,
              lineHeight: 1.2
            }
          }
        : {
            '& .MuiChip-label': {
              px: size === 'small' ? 0.85 : 1.1
            }
          })
    },
    ...(Array.isArray(sx) ? sx : sx ? [sx] : [])
  ];

  return (
    <Tooltip
      title={<PurityTierTooltipContent meta={meta} isUntested={isUntested} resolvedScore={resolvedScore} rawDetail={rawDetail} />}
      arrow
      enterDelay={150}
    >
      <Box component="span" sx={{ display: 'inline-flex', alignItems: 'center' }}>
        <Chip label={chipLabel} size={size} variant="outlined" sx={chipSx} />
      </Box>
    </Tooltip>
  );
});

PurityTierChipView.propTypes = {
  node: PropTypes.shape({
    PurityTier: PropTypes.string,
    PurityScore: PropTypes.number,
    PurityDetail: PropTypes.oneOfType([PropTypes.string, PropTypes.object]),
    QualityStatus: PropTypes.string
  }),
  tier: PropTypes.string,
  score: PropTypes.number,
  detail: PropTypes.oneOfType([PropTypes.string, PropTypes.object]),
  size: PropTypes.oneOf(['small', 'medium']),
  compact: PropTypes.bool,
  showScore: PropTypes.bool,
  hideUntested: PropTypes.bool,
  sx: PropTypes.oneOfType([PropTypes.object, PropTypes.array, PropTypes.func]),
  isDark: PropTypes.bool.isRequired,
  t: PropTypes.func.isRequired
};

function PurityTierChipStandalone(props) {
  const { t } = useTranslation();
  const { isDark } = useResolvedColorScheme();
  return <PurityTierChipView {...props} isDark={isDark} t={t} />;
}

/**
 * 节点五档 IP 纯净度徽章组件（S / A / B / C / D / untested）
 */
const PurityTierChip = memo(function PurityTierChip({ isDark, t, ...rest }) {
  if (isDark !== undefined && t) {
    return <PurityTierChipView {...rest} isDark={isDark} t={t} />;
  }
  return <PurityTierChipStandalone {...rest} />;
});

PurityTierChip.propTypes = {
  node: PropTypes.shape({
    PurityTier: PropTypes.string,
    PurityScore: PropTypes.number,
    PurityDetail: PropTypes.oneOfType([PropTypes.string, PropTypes.object]),
    QualityStatus: PropTypes.string
  }),
  tier: PropTypes.string,
  score: PropTypes.number,
  detail: PropTypes.oneOfType([PropTypes.string, PropTypes.object]),
  size: PropTypes.oneOf(['small', 'medium']),
  compact: PropTypes.bool,
  showScore: PropTypes.bool,
  hideUntested: PropTypes.bool,
  sx: PropTypes.oneOfType([PropTypes.object, PropTypes.array, PropTypes.func]),
  isDark: PropTypes.bool,
  t: PropTypes.func
};

export default PurityTierChip;
