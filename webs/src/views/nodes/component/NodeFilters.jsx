import { memo, useMemo, useState } from 'react';
import { useTranslation } from 'react-i18next';
import PropTypes from 'prop-types';

// material-ui
import { useTheme } from '@mui/material/styles';
import Autocomplete from '@mui/material/Autocomplete';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Chip from '@mui/material/Chip';
import FormControl from '@mui/material/FormControl';
import InputAdornment from '@mui/material/InputAdornment';
import InputLabel from '@mui/material/InputLabel';
import MenuItem from '@mui/material/MenuItem';
import Select from '@mui/material/Select';
import Stack from '@mui/material/Stack';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';
import Alert from '@mui/material/Alert';
import IconButton from '@mui/material/IconButton';
import Accordion from '@mui/material/Accordion';
import AccordionSummary from '@mui/material/AccordionSummary';
import AccordionDetails from '@mui/material/AccordionDetails';
import AddIcon from '@mui/icons-material/Add';
import DeleteOutlineIcon from '@mui/icons-material/DeleteOutline';
import ExpandMoreIcon from '@mui/icons-material/ExpandMore';
import useResolvedColorScheme from 'hooks/useResolvedColorScheme';

// utils
import {
  createEmptyUnlockRule,
  formatCountry,
  formatUnlockProviderLabel,
  getPurityTierMeta,
  getUnlockProviderOptions,
  getUnlockRuleModeOptions,
  getUnlockStatusOptions,
  PURITY_TIER_OPTIONS,
  QUALITY_STATUS_OPTIONS,
  STATUS_OPTIONS,
  UNTAGGED_NODE_FILTER_VALUE
} from '../utils';
import { getNodeActionButtonSx, getNodeColorChipSx, getNodeFieldControlSx, getNodeThemeTokens } from '../nodeTheme';
import { withAlpha } from 'utils/colorUtils';

const UNGROUPED_GROUP_VALUE = '\u672a\u5206\u7ec4';
const BAD_DELAY_TAG_NAME = '延迟不达标';
const NEGATIVE_TAG_PATTERN = /不达标|失败|超时|异常|淘汰|bad|fail|timeout|slow/i;

const getTagOptionName = (option) => (typeof option === 'string' ? option : option?.name || '');

const NodeFilters = memo(function NodeFilters({
  searchQuery,
  setSearchQuery,
  groupFilter,
  setGroupFilter,
  sourceFilter,
  setSourceFilter,
  maxDelay,
  setMaxDelay,
  minSpeed,
  setMinSpeed,
  maxFraudScore,
  setMaxFraudScore,
  speedStatusFilter,
  setSpeedStatusFilter,
  delayStatusFilter,
  setDelayStatusFilter,
  residentialType,
  setResidentialType,
  ipType,
  setIpType,
  qualityStatus,
  setQualityStatus,
  purityTiers,
  setPurityTiers,
  unlockRules,
  setUnlockRules,
  unlockRuleMode,
  setUnlockRuleMode,
  countryFilter,
  setCountryFilter,
  tagFilter,
  setTagFilter,
  excludeTagFilter,
  setExcludeTagFilter,
  protocolFilter,
  setProtocolFilter,
  groupOptions,
  sourceOptions,
  countryOptions,
  tagOptions,
  protocolOptions,
  onReset
}) {
  const { t } = useTranslation();
  const theme = useTheme();
  const { isDark } = useResolvedColorScheme();
  const tokens = useMemo(() => getNodeThemeTokens(theme, isDark), [theme, isDark]);
  const fieldControlSx = useMemo(() => getNodeFieldControlSx(tokens), [tokens]);
  const unlockProviderOptions = getUnlockProviderOptions();
  const normalizedUnlockRules = Array.isArray(unlockRules) ? unlockRules : [];
  const [unlockExpanded, setUnlockExpanded] = useState(false);
  const allLabel = t('common.all');

  const normalizedTagOptions = useMemo(() => (Array.isArray(tagOptions) ? tagOptions : []), [tagOptions]);
  const normalizedTagFilter = useMemo(() => (Array.isArray(tagFilter) ? tagFilter : []), [tagFilter]);
  const normalizedExcludeTagFilter = useMemo(() => (Array.isArray(excludeTagFilter) ? excludeTagFilter : []), [excludeTagFilter]);

  const tagFilterOptions = useMemo(
    () => [{ name: UNTAGGED_NODE_FILTER_VALUE, isUntagged: true }, ...normalizedTagOptions],
    [normalizedTagOptions]
  );

  const getTagDisplayLabel = (option) => {
    const name = getTagOptionName(option);
    return name === UNTAGGED_NODE_FILTER_VALUE ? t('nodes.filters.untaggedOption') : name;
  };

  const badDelayTagOption = useMemo(
    () => normalizedTagOptions.find((item) => item.name === BAD_DELAY_TAG_NAME) || null,
    [normalizedTagOptions]
  );

  const quickExcludeTagOptions = useMemo(() => {
    if (normalizedTagOptions.length === 0) return [];
    const baseList =
      normalizedTagOptions.length <= 4
        ? [...normalizedTagOptions]
        : normalizedTagOptions.filter((item) => NEGATIVE_TAG_PATTERN.test(item.name || ''));

    return baseList.sort((a, b) => {
      if (a.name === BAD_DELAY_TAG_NAME) return -1;
      if (b.name === BAD_DELAY_TAG_NAME) return 1;
      return 0;
    });
  }, [normalizedTagOptions]);

  const isTagExcluded = (tagName) => normalizedExcludeTagFilter.some((item) => getTagOptionName(item) === tagName);

  const handleIncludeTagsChange = (_, newValue) => {
    setTagFilter(newValue);
    const nextNames = new Set(newValue.map(getTagOptionName));
    if (nextNames.size > 0) {
      setExcludeTagFilter((prev) => prev.filter((item) => !nextNames.has(getTagOptionName(item))));
    }
  };

  const handleExcludeTagsChange = (_, newValue) => {
    setExcludeTagFilter(newValue);
    const nextNames = new Set(newValue.map(getTagOptionName));
    if (nextNames.size > 0) {
      setTagFilter((prev) => prev.filter((item) => !nextNames.has(getTagOptionName(item))));
    }
  };

  const toggleQuickExcludeTag = (tagOption) => {
    const tagName = getTagOptionName(tagOption);
    if (!tagName) return;
    if (isTagExcluded(tagName)) {
      setExcludeTagFilter((prev) => prev.filter((item) => getTagOptionName(item) !== tagName));
    } else {
      setExcludeTagFilter((prev) => [...prev, tagOption]);
      setTagFilter((prev) => prev.filter((item) => getTagOptionName(item) !== tagName));
    }
  };

  // 快捷筛选激活态判定
  const isDelayOkActive = delayStatusFilter === 'success' && String(maxDelay) === '999';
  const isFastActive = delayStatusFilter === 'success' && String(maxDelay) === '300';
  const isNotFailedActive = delayStatusFilter === 'not_failed';
  const isHighPurityActive =
    Array.isArray(purityTiers) && purityTiers.length === 2 && purityTiers.includes('S') && purityTiers.includes('A');
  const isNativeResidentialActive = ipType === 'native' && residentialType === 'residential';

  const handleToggleDelayOk = () => {
    if (isDelayOkActive) {
      setDelayStatusFilter('');
      setMaxDelay('');
      if (badDelayTagOption) {
        setExcludeTagFilter((prev) => prev.filter((item) => getTagOptionName(item) !== BAD_DELAY_TAG_NAME));
      }
    } else {
      setDelayStatusFilter('success');
      setMaxDelay('999');
      if (badDelayTagOption) {
        setExcludeTagFilter((prev) =>
          prev.some((item) => getTagOptionName(item) === BAD_DELAY_TAG_NAME) ? prev : [...prev, badDelayTagOption]
        );
        setTagFilter((prev) => prev.filter((item) => getTagOptionName(item) !== BAD_DELAY_TAG_NAME));
      }
    }
  };

  const handleToggleFast = () => {
    if (isFastActive) {
      setDelayStatusFilter('');
      setMaxDelay('');
    } else {
      setDelayStatusFilter('success');
      setMaxDelay('300');
    }
  };

  const handleToggleNotFailed = () => {
    setDelayStatusFilter(isNotFailedActive ? '' : 'not_failed');
  };

  const handleToggleHighPurity = () => {
    setPurityTiers(isHighPurityActive ? [] : ['S', 'A']);
  };

  const handleToggleNativeResidential = () => {
    if (isNativeResidentialActive) {
      setIpType('');
      setResidentialType('');
    } else {
      setIpType('native');
      setResidentialType('residential');
    }
  };

  const buildQuickPresetChipSx = (active, accentColor) => ({
    height: 26,
    fontSize: 12,
    fontWeight: active ? 700 : 500,
    borderRadius: 1.75,
    transition: 'all 0.16s ease',
    color: active ? (isDark ? '#0f172a' : '#ffffff') : tokens.primaryText,
    bgcolor: active ? accentColor : tokens.nestedPanelSurface,
    border: '1px solid',
    borderColor: active ? accentColor : tokens.softBorder,
    '&:hover': {
      bgcolor: active ? accentColor : withAlpha(accentColor, isDark ? 0.16 : 0.1),
      borderColor: accentColor
    }
  });

  const excludeAccent = isDark ? '#fb7185' : '#e11d48';

  const updateUnlockRule = (index, patch) => {
    setUnlockRules(normalizedUnlockRules.map((rule, ruleIndex) => (ruleIndex === index ? { ...rule, ...patch } : rule)));
  };

  const addUnlockRule = () => setUnlockRules([...normalizedUnlockRules, createEmptyUnlockRule()]);

  const removeUnlockRule = (index) => {
    const nextRules = normalizedUnlockRules.filter((_, ruleIndex) => ruleIndex !== index);
    setUnlockRules(nextRules);
  };

  return (
    <Stack
      direction="row"
      spacing={2}
      sx={{
        mb: 2,
        p: 2,
        borderRadius: 2.5,
        bgcolor: tokens.toolbarSurface,
        border: '1px solid',
        borderColor: tokens.softBorder,
        alignItems: 'flex-start'
      }}
      flexWrap="wrap"
      useFlexGap
    >
      {/* 快捷筛选胶囊栏 */}
      <Stack
        direction="row"
        spacing={0.85}
        flexWrap="wrap"
        useFlexGap
        alignItems="center"
        sx={{
          width: '100%',
          pb: 1.25,
          borderBottom: '1px dashed',
          borderColor: tokens.softBorder
        }}
      >
        <Typography variant="caption" fontWeight={700} sx={{ color: tokens.secondaryText, mr: 0.5, whiteSpace: 'nowrap' }}>
          ⚡ {t('nodes.filters.quickPresets.title')}
        </Typography>
        <Chip
          clickable
          size="small"
          label={`✅ ${t('nodes.filters.quickPresets.delayOk')}`}
          onClick={handleToggleDelayOk}
          sx={buildQuickPresetChipSx(isDelayOkActive, isDark ? '#34d399' : '#059669')}
        />
        <Chip
          clickable
          size="small"
          label={`⚡ ${t('nodes.filters.quickPresets.fastNodes')}`}
          onClick={handleToggleFast}
          sx={buildQuickPresetChipSx(isFastActive, isDark ? '#38bdf8' : '#0284c7')}
        />
        <Chip
          clickable
          size="small"
          label={`🛡️ ${t('nodes.filters.quickPresets.excludeFailed')}`}
          onClick={handleToggleNotFailed}
          sx={buildQuickPresetChipSx(isNotFailedActive, isDark ? '#60a5fa' : '#2563eb')}
        />
        {quickExcludeTagOptions.map((opt) => {
          const active = isTagExcluded(opt.name);
          return (
            <Chip
              key={`quick-exclude-${opt.name}`}
              clickable
              size="small"
              label={`🚫 ${t('nodes.filters.quickPresets.excludeTag', { tag: opt.name })}`}
              onClick={() => toggleQuickExcludeTag(opt)}
              sx={buildQuickPresetChipSx(active, excludeAccent)}
            />
          );
        })}
        <Chip
          clickable
          size="small"
          label={`🏆 ${t('nodes.filters.quickPresets.highPurity')}`}
          onClick={handleToggleHighPurity}
          sx={buildQuickPresetChipSx(isHighPurityActive, isDark ? '#fbbf24' : '#d97706')}
        />
        <Chip
          clickable
          size="small"
          label={`🏠 ${t('nodes.filters.quickPresets.nativeResidential')}`}
          onClick={handleToggleNativeResidential}
          sx={buildQuickPresetChipSx(isNativeResidentialActive, isDark ? '#a78bfa' : '#7c3aed')}
        />
      </Stack>

      <FormControl size="small" sx={{ minWidth: 120, ...fieldControlSx }}>
        <InputLabel>{t('nodes.filters.group')}</InputLabel>
        <Select value={groupFilter} label={t('nodes.filters.group')} onChange={(e) => setGroupFilter(e.target.value)} variant={'outlined'}>
          <MenuItem value="">{allLabel}</MenuItem>
          <MenuItem value={UNGROUPED_GROUP_VALUE}>{t('nodes.filters.ungrouped')}</MenuItem>
          {groupOptions.map((group) => (
            <MenuItem key={group} value={group}>
              {group}
            </MenuItem>
          ))}
        </Select>
      </FormControl>
      <TextField
        size="small"
        placeholder={t('nodes.filters.searchPlaceholder')}
        value={searchQuery}
        onChange={(e) => setSearchQuery(e.target.value)}
        sx={{ minWidth: 200, flex: { xs: '1 1 100%', md: '1 1 220px' }, ...fieldControlSx }}
      />
      <FormControl size="small" sx={{ minWidth: 120, ...fieldControlSx }}>
        <InputLabel>{t('nodes.filters.source')}</InputLabel>
        <Select
          value={sourceFilter}
          label={t('nodes.filters.source')}
          onChange={(e) => setSourceFilter(e.target.value)}
          variant={'outlined'}
        >
          <MenuItem value="">{allLabel}</MenuItem>
          {sourceOptions.map((source) => (
            <MenuItem key={source} value={source}>
              {source === 'manual' ? t('nodes.filters.manualSource') : source}
            </MenuItem>
          ))}
        </Select>
      </FormControl>
      <FormControl size="small" sx={{ minWidth: 120, ...fieldControlSx }}>
        <InputLabel>{t('nodes.filters.protocol')}</InputLabel>
        <Select
          value={protocolFilter}
          label={t('nodes.filters.protocol')}
          onChange={(e) => setProtocolFilter(e.target.value)}
          variant={'outlined'}
        >
          <MenuItem value="">{allLabel}</MenuItem>
          {protocolOptions.map((protocol) => (
            <MenuItem key={protocol} value={protocol}>
              {protocol.toUpperCase()}
            </MenuItem>
          ))}
        </Select>
      </FormControl>
      <FormControl size="small" sx={{ minWidth: 145, ...fieldControlSx }}>
        <InputLabel>{t('nodes.filters.delayStatus')}</InputLabel>
        <Select value={delayStatusFilter} label={t('nodes.filters.delayStatus')} onChange={(e) => setDelayStatusFilter(e.target.value)}>
          {STATUS_OPTIONS.map((opt) => (
            <MenuItem key={opt.value} value={opt.value}>
              {opt.labelKey ? t(opt.labelKey, opt.label) : opt.label}
            </MenuItem>
          ))}
        </Select>
      </FormControl>
      <FormControl size="small" sx={{ minWidth: 145, ...fieldControlSx }}>
        <InputLabel>{t('nodes.filters.speedStatus')}</InputLabel>
        <Select value={speedStatusFilter} label={t('nodes.filters.speedStatus')} onChange={(e) => setSpeedStatusFilter(e.target.value)}>
          {STATUS_OPTIONS.map((opt) => (
            <MenuItem key={opt.value} value={opt.value}>
              {opt.labelKey ? t(opt.labelKey, opt.label) : opt.label}
            </MenuItem>
          ))}
        </Select>
      </FormControl>
      <TextField
        size="small"
        label={t('nodes.filters.maxDelay')}
        placeholder="999"
        type="number"
        value={maxDelay}
        onChange={(e) => setMaxDelay(e.target.value)}
        sx={{ width: 150, ...fieldControlSx }}
        InputProps={{ endAdornment: <InputAdornment position="end">ms</InputAdornment> }}
      />
      <TextField
        size="small"
        label={t('nodes.filters.minSpeed')}
        placeholder="5"
        type="number"
        value={minSpeed}
        onChange={(e) => setMinSpeed(e.target.value)}
        sx={{ width: 150, ...fieldControlSx }}
        InputProps={{ endAdornment: <InputAdornment position="end">MB/s</InputAdornment> }}
      />
      <TextField
        size="small"
        label={t('nodes.filters.maxFraudScore')}
        placeholder="50"
        type="number"
        value={maxFraudScore}
        onChange={(e) => setMaxFraudScore(e.target.value)}
        sx={{ width: 160, ...fieldControlSx }}
      />
      <FormControl size="small" sx={{ minWidth: 140, ...fieldControlSx }}>
        <InputLabel>{t('nodes.filters.qualityStatus')}</InputLabel>
        <Select value={qualityStatus} label={t('nodes.filters.qualityStatus')} onChange={(e) => setQualityStatus(e.target.value)}>
          {QUALITY_STATUS_OPTIONS.map((opt) => (
            <MenuItem key={opt.value} value={opt.value}>
              {opt.labelKey ? t(opt.labelKey, opt.label) : opt.label}
            </MenuItem>
          ))}
        </Select>
      </FormControl>
      <Autocomplete
        multiple
        size="small"
        disableCloseOnSelect
        options={PURITY_TIER_OPTIONS.map((opt) => opt.value)}
        value={purityTiers}
        onChange={(_, newValue) => setPurityTiers(newValue)}
        sx={{ minWidth: 190, maxWidth: 280, ...fieldControlSx }}
        getOptionLabel={(option) => {
          const meta = getPurityTierMeta(option);
          return t(meta.shortLabelKey, meta.label);
        }}
        renderOption={(props, option) => {
          const { key, ...otherProps } = props;
          const meta = getPurityTierMeta(option);
          const accent = isDark ? meta.darkColor : meta.color;
          return (
            <li key={key} {...otherProps}>
              <Stack direction="row" spacing={1} alignItems="center">
                <Box
                  sx={{
                    width: 8,
                    height: 8,
                    borderRadius: '50%',
                    bgcolor: accent,
                    flexShrink: 0
                  }}
                />
                <Typography variant="body2">{t(meta.labelKey, meta.label)}</Typography>
              </Stack>
            </li>
          );
        }}
        renderTags={(value, getTagProps) =>
          value.map((option, index) => {
            const { key, ...tagProps } = getTagProps({ index });
            const meta = getPurityTierMeta(option);
            const accent = isDark ? meta.darkColor : meta.color;
            return (
              <Chip
                key={key}
                size="small"
                label={t(meta.shortLabelKey, meta.value)}
                {...tagProps}
                sx={{
                  height: 22,
                  fontWeight: 700,
                  color: accent,
                  bgcolor: withAlpha(accent, isDark ? 0.18 : 0.11),
                  border: '1px solid',
                  borderColor: withAlpha(accent, isDark ? 0.42 : 0.34),
                  '& .MuiChip-deleteIcon': {
                    color: withAlpha(accent, 0.78),
                    '&:hover': { color: accent }
                  }
                }}
              />
            );
          })
        }
        renderInput={(params) => (
          <TextField
            {...params}
            label={t('nodes.filters.purityTiers')}
            placeholder={purityTiers.length === 0 ? t('nodes.filters.purityTiersPlaceholder') : ''}
          />
        )}
      />
      <FormControl size="small" sx={{ minWidth: 120, ...fieldControlSx }}>
        <InputLabel>{t('nodes.filters.residentialType')}</InputLabel>
        <Select value={residentialType} label={t('nodes.filters.residentialType')} onChange={(e) => setResidentialType(e.target.value)}>
          <MenuItem value="">{allLabel}</MenuItem>
          <MenuItem value="residential">{t('nodeConditions.residential.residential')}</MenuItem>
          <MenuItem value="datacenter">{t('nodeConditions.residential.datacenter')}</MenuItem>
          <MenuItem value="untested">{t('nodeConditions.residential.untested')}</MenuItem>
        </Select>
      </FormControl>
      <FormControl size="small" sx={{ minWidth: 120, ...fieldControlSx }}>
        <InputLabel>{t('nodes.filters.ipType')}</InputLabel>
        <Select value={ipType} label={t('nodes.filters.ipType')} onChange={(e) => setIpType(e.target.value)}>
          <MenuItem value="">{allLabel}</MenuItem>
          <MenuItem value="native">{t('nodeConditions.ipType.native')}</MenuItem>
          <MenuItem value="broadcast">{t('nodeConditions.ipType.broadcast')}</MenuItem>
          <MenuItem value="untested">{t('nodeConditions.ipType.untested')}</MenuItem>
        </Select>
      </FormControl>
      {countryOptions.length > 0 && (
        <Autocomplete
          multiple
          size="small"
          options={countryOptions}
          value={countryFilter}
          onChange={(_, newValue) => setCountryFilter(newValue)}
          sx={{ minWidth: 150, ...fieldControlSx }}
          getOptionLabel={(option) => formatCountry(option)}
          renderOption={(props, option) => {
            const { key, ...otherProps } = props;
            return (
              <li key={key} {...otherProps}>
                {formatCountry(option)}
              </li>
            );
          }}
          renderTags={(value, getTagProps) =>
            value.map((option, index) => {
              const { key, ...tagProps } = getTagProps({ index });
              return (
                <Chip
                  key={key}
                  label={formatCountry(option)}
                  size="small"
                  sx={{
                    ...getNodeColorChipSx(theme, tokens, theme.palette.primary.main, { deletable: true }),
                    bgcolor: tokens.isDark ? withAlpha(theme.palette.primary.main, 0.12) : undefined,
                    borderColor: tokens.isDark ? withAlpha(theme.palette.primary.main, 0.3) : undefined
                  }}
                  {...tagProps}
                />
              );
            })
          }
          renderInput={(params) => (
            <TextField {...params} label={t('nodes.filters.countryCode')} placeholder={t('nodes.filters.countryPlaceholder')} />
          )}
        />
      )}
      <Autocomplete
        multiple
        size="small"
        disableCloseOnSelect
        options={tagFilterOptions}
        value={normalizedTagFilter}
        onChange={handleIncludeTagsChange}
        sx={{ minWidth: 185, maxWidth: 280, ...fieldControlSx }}
        getOptionLabel={getTagDisplayLabel}
        isOptionEqualToValue={(option, value) => getTagOptionName(option) === getTagOptionName(value)}
        renderOption={(props, option) => {
          const { key, ...otherProps } = props;
          const isUntagged = getTagOptionName(option) === UNTAGGED_NODE_FILTER_VALUE;
          return (
            <li key={key} {...otherProps}>
              <Box
                sx={{
                  width: 11,
                  height: 11,
                  borderRadius: '50%',
                  backgroundColor: isUntagged ? 'transparent' : option.color || tokens.palette.primary.main,
                  border: isUntagged ? `1.5px dashed ${tokens.secondaryText}` : 'none',
                  mr: 1,
                  flexShrink: 0
                }}
              />
              {getTagDisplayLabel(option)}
            </li>
          );
        }}
        renderTags={(value, getTagProps) =>
          value.map((option, index) => {
            const { key, ...tagProps } = getTagProps({ index });
            const isUntagged = getTagOptionName(option) === UNTAGGED_NODE_FILTER_VALUE;
            const chipColor = isUntagged ? theme.palette.text.secondary : option.color || theme.palette.primary.main;
            return (
              <Chip
                key={key}
                label={getTagDisplayLabel(option)}
                size="small"
                sx={{
                  ...getNodeColorChipSx(theme, tokens, chipColor, { deletable: true }),
                  bgcolor: tokens.isDark ? withAlpha(chipColor, 0.14) : undefined,
                  borderColor: tokens.isDark ? withAlpha(chipColor, 0.34) : undefined
                }}
                {...tagProps}
              />
            );
          })
        }
        renderInput={(params) => (
          <TextField
            {...params}
            label={t('nodes.filters.tags')}
            placeholder={normalizedTagFilter.length === 0 ? t('nodes.filters.tagsPlaceholder') : ''}
            sx={fieldControlSx}
          />
        )}
      />
      <Autocomplete
        multiple
        size="small"
        disableCloseOnSelect
        options={tagFilterOptions}
        value={normalizedExcludeTagFilter}
        onChange={handleExcludeTagsChange}
        sx={{ minWidth: 185, maxWidth: 280, ...fieldControlSx }}
        getOptionLabel={getTagDisplayLabel}
        isOptionEqualToValue={(option, value) => getTagOptionName(option) === getTagOptionName(value)}
        renderOption={(props, option) => {
          const { key, ...otherProps } = props;
          const isUntagged = getTagOptionName(option) === UNTAGGED_NODE_FILTER_VALUE;
          return (
            <li key={key} {...otherProps}>
              <Box
                sx={{
                  width: 11,
                  height: 11,
                  borderRadius: '50%',
                  backgroundColor: isUntagged ? 'transparent' : option.color || excludeAccent,
                  border: isUntagged ? `1.5px dashed ${excludeAccent}` : 'none',
                  mr: 1,
                  flexShrink: 0
                }}
              />
              {getTagDisplayLabel(option)}
            </li>
          );
        }}
        renderTags={(value, getTagProps) =>
          value.map((option, index) => {
            const { key, ...tagProps } = getTagProps({ index });
            return (
              <Chip
                key={key}
                label={`🚫 ${getTagDisplayLabel(option)}`}
                size="small"
                {...tagProps}
                sx={{
                  height: 22,
                  fontWeight: 600,
                  color: excludeAccent,
                  bgcolor: withAlpha(excludeAccent, isDark ? 0.18 : 0.1),
                  border: '1px solid',
                  borderColor: withAlpha(excludeAccent, isDark ? 0.45 : 0.36),
                  '& .MuiChip-deleteIcon': {
                    color: withAlpha(excludeAccent, 0.78),
                    '&:hover': { color: excludeAccent }
                  }
                }}
              />
            );
          })
        }
        renderInput={(params) => (
          <TextField
            {...params}
            label={t('nodes.filters.excludeTags')}
            placeholder={normalizedExcludeTagFilter.length === 0 ? t('nodes.filters.excludeTagsPlaceholder') : ''}
            sx={fieldControlSx}
          />
        )}
      />
      <Box sx={{ width: '100%', minWidth: 320 }}>
        <Accordion
          expanded={unlockExpanded}
          onChange={(_, expanded) => setUnlockExpanded(expanded)}
          sx={{
            boxShadow: 'none',
            border: '1px solid',
            borderColor: tokens.softBorder,
            borderRadius: 2,
            bgcolor: tokens.nestedPanelSurface,
            '&:before': { display: 'none' }
          }}
        >
          <AccordionSummary expandIcon={<ExpandMoreIcon />} sx={{ minHeight: 56 }}>
            <Stack spacing={0.25} sx={{ width: '100%' }}>
              <Typography variant="subtitle2">{t('nodes.filters.unlock.title')}</Typography>
              <Typography variant="caption" color="text.secondary">
                {normalizedUnlockRules.length > 0
                  ? t('nodes.filters.unlock.summary', {
                      count: normalizedUnlockRules.length,
                      mode: unlockRuleMode === 'and' ? t('nodes.filters.unlock.modeAll') : t('nodes.filters.unlock.modeAny')
                    })
                  : t('nodes.filters.unlock.emptySummary')}
              </Typography>
            </Stack>
          </AccordionSummary>
          <AccordionDetails>
            <Stack spacing={1.5}>
              <Alert severity="info" variant="outlined">
                {t('nodes.filters.unlock.description')}
              </Alert>
              <Stack direction={{ xs: 'column', md: 'row' }} spacing={1.5} alignItems={{ md: 'center' }}>
                <FormControl size="small" sx={{ minWidth: 200, ...fieldControlSx }}>
                  <InputLabel>{t('nodes.filters.unlock.relation')}</InputLabel>
                  <Select
                    value={unlockRuleMode || 'or'}
                    label={t('nodes.filters.unlock.relation')}
                    onChange={(e) => setUnlockRuleMode(e.target.value)}
                  >
                    {getUnlockRuleModeOptions().map((option) => (
                      <MenuItem key={option.value} value={option.value}>
                        {option.labelKey ? t(option.labelKey, option.label) : option.label}
                      </MenuItem>
                    ))}
                  </Select>
                </FormControl>
                <Typography variant="caption" color="text.secondary">
                  {unlockRuleMode === 'and' ? t('nodes.filters.unlock.andHelper') : t('nodes.filters.unlock.orHelper')}
                </Typography>
              </Stack>
              {normalizedUnlockRules.length > 0 ? (
                normalizedUnlockRules.map((rule, index) => (
                  <Stack
                    key={`node-unlock-rule-${index}`}
                    direction={{ xs: 'column', md: 'row' }}
                    spacing={1.5}
                    alignItems={{ md: 'flex-start' }}
                  >
                    <Autocomplete
                      size="small"
                      options={unlockProviderOptions}
                      value={unlockProviderOptions.find((item) => item.value === rule.provider) || null}
                      onChange={(_, newValue) => updateUnlockRule(index, { provider: newValue?.value || '' })}
                      getOptionLabel={(option) =>
                        option?.labelKey
                          ? t(option.labelKey, option.label || option.value)
                          : option?.label || formatUnlockProviderLabel(option?.value || '')
                      }
                      sx={{ minWidth: 220, flex: 1, ...fieldControlSx }}
                      renderOption={(props, option) => (
                        <li {...props} key={option.value}>
                          <Box>
                            <Typography variant="body2">
                              {option.labelKey ? t(option.labelKey, option.label || option.value) : option.label}
                            </Typography>
                            <Typography variant="caption" color="text.secondary">
                              {option.description || option.value}
                            </Typography>
                          </Box>
                        </li>
                      )}
                      renderInput={(params) => <TextField {...params} label="Provider" sx={fieldControlSx} />}
                    />
                    <FormControl size="small" sx={{ minWidth: 180, ...fieldControlSx }}>
                      <InputLabel>{t('nodes.filters.unlock.status')}</InputLabel>
                      <Select
                        value={rule.status || ''}
                        label={t('nodes.filters.unlock.status')}
                        onChange={(e) => updateUnlockRule(index, { status: e.target.value })}
                      >
                        {getUnlockStatusOptions(true).map((opt) => (
                          <MenuItem key={opt.value || 'all'} value={opt.value}>
                            {opt.labelKey ? t(opt.labelKey, opt.label) : opt.label}
                          </MenuItem>
                        ))}
                      </Select>
                    </FormControl>
                    <TextField
                      size="small"
                      label={t('nodes.filters.unlock.keyword')}
                      value={rule.keyword || ''}
                      onChange={(e) => updateUnlockRule(index, { keyword: e.target.value })}
                      sx={{ minWidth: 220, flex: 1, ...fieldControlSx }}
                    />
                    <IconButton color="error" onClick={() => removeUnlockRule(index)} sx={{ alignSelf: { xs: 'flex-end', md: 'center' } }}>
                      <DeleteOutlineIcon fontSize="small" />
                    </IconButton>
                  </Stack>
                ))
              ) : (
                <Alert severity="info" variant="outlined">
                  {t('nodes.filters.unlock.inactive')}
                </Alert>
              )}
              <Box>
                <Button size="small" startIcon={<AddIcon />} variant="outlined" onClick={addUnlockRule}>
                  {t('nodes.filters.unlock.addRule')}
                </Button>
              </Box>
            </Stack>
          </AccordionDetails>
        </Accordion>
      </Box>
      <Button onClick={onReset} sx={getNodeActionButtonSx(theme, tokens, tokens.palette.text.secondary)}>
        {t('common.reset')}
      </Button>
    </Stack>
  );
});

NodeFilters.propTypes = {
  searchQuery: PropTypes.string.isRequired,
  setSearchQuery: PropTypes.func.isRequired,
  groupFilter: PropTypes.string.isRequired,
  setGroupFilter: PropTypes.func.isRequired,
  sourceFilter: PropTypes.string.isRequired,
  setSourceFilter: PropTypes.func.isRequired,
  maxDelay: PropTypes.string.isRequired,
  setMaxDelay: PropTypes.func.isRequired,
  minSpeed: PropTypes.string.isRequired,
  setMinSpeed: PropTypes.func.isRequired,
  maxFraudScore: PropTypes.string.isRequired,
  setMaxFraudScore: PropTypes.func.isRequired,
  speedStatusFilter: PropTypes.string.isRequired,
  setSpeedStatusFilter: PropTypes.func.isRequired,
  delayStatusFilter: PropTypes.string.isRequired,
  setDelayStatusFilter: PropTypes.func.isRequired,
  residentialType: PropTypes.string.isRequired,
  setResidentialType: PropTypes.func.isRequired,
  ipType: PropTypes.string.isRequired,
  setIpType: PropTypes.func.isRequired,
  qualityStatus: PropTypes.string.isRequired,
  setQualityStatus: PropTypes.func.isRequired,
  purityTiers: PropTypes.array.isRequired,
  setPurityTiers: PropTypes.func.isRequired,
  unlockRules: PropTypes.array.isRequired,
  setUnlockRules: PropTypes.func.isRequired,
  unlockRuleMode: PropTypes.string.isRequired,
  setUnlockRuleMode: PropTypes.func.isRequired,
  countryFilter: PropTypes.array.isRequired,
  setCountryFilter: PropTypes.func.isRequired,
  tagFilter: PropTypes.array.isRequired,
  setTagFilter: PropTypes.func.isRequired,
  excludeTagFilter: PropTypes.array.isRequired,
  setExcludeTagFilter: PropTypes.func.isRequired,
  protocolFilter: PropTypes.string.isRequired,
  setProtocolFilter: PropTypes.func.isRequired,
  groupOptions: PropTypes.array.isRequired,
  sourceOptions: PropTypes.array.isRequired,
  countryOptions: PropTypes.array.isRequired,
  tagOptions: PropTypes.array.isRequired,
  protocolOptions: PropTypes.array.isRequired,
  onReset: PropTypes.func.isRequired
};

export default NodeFilters;
