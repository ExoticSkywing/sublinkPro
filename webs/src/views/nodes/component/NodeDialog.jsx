import PropTypes from 'prop-types';
import { useRef, useState } from 'react';

// material-ui
import { useTheme } from '@mui/material/styles';
import Alert from '@mui/material/Alert';
import Autocomplete from '@mui/material/Autocomplete';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Chip from '@mui/material/Chip';
import CircularProgress from '@mui/material/CircularProgress';
import Dialog from '@mui/material/Dialog';
import DialogActions from '@mui/material/DialogActions';
import DialogContent from '@mui/material/DialogContent';
import DialogTitle from '@mui/material/DialogTitle';
import Stack from '@mui/material/Stack';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';
import CloudUploadOutlinedIcon from '@mui/icons-material/CloudUploadOutlined';
import InsertDriveFileOutlinedIcon from '@mui/icons-material/InsertDriveFileOutlined';
import useResolvedColorScheme from 'hooks/useResolvedColorScheme';
import { useTranslation } from 'react-i18next';

// project imports
import SearchableNodeSelect from 'components/SearchableNodeSelect';
import { withAlpha } from 'utils/colorUtils';
import { getNodeColorChipSx, getNodeDialogPaperSx, getNodeFieldControlSx, getNodeThemeTokens } from '../nodeTheme';
import {
  ACCEPTED_NODE_FILE_EXTENSIONS,
  MAX_NODE_UPLOAD_FILE_BYTES,
  detectImportContentFormat,
  formatImportFileSize,
  isLikelyBinaryBytes
} from './nodeImportUtils';

const FORMAT_CHIP_COLOR = {
  clash_yaml: 'primary',
  wireguard: 'secondary',
  base64: 'info',
  links: 'default'
};

/**
 * 添加/编辑节点对话框
 */
export default function NodeDialog({
  open,
  isEdit,
  nodeForm,
  setNodeForm,
  uploadedFiles = [],
  setUploadedFiles,
  submitting = false,
  groupOptions,
  proxyNodeOptions,
  loadingProxyNodes,
  tagOptions,
  onClose,
  onSubmit,
  onFetchProxyNodes
}) {
  const theme = useTheme();
  const { t } = useTranslation();
  const { isDark } = useResolvedColorScheme();
  const tokens = getNodeThemeTokens(theme, isDark);
  const fieldControlSx = getNodeFieldControlSx(tokens);
  const fileInputRef = useRef(null);
  const fileCounterRef = useRef(0);
  const [isDragging, setIsDragging] = useState(false);
  const [uploadError, setUploadError] = useState('');

  const getFormatLabel = (format) => {
    switch (format) {
      case 'clash_yaml':
        return t('nodes.dialog.upload.formats.clashYaml');
      case 'wireguard':
        return t('nodes.dialog.upload.formats.wireguard');
      case 'base64':
        return t('nodes.dialog.upload.formats.base64');
      default:
        return t('nodes.dialog.upload.formats.links');
    }
  };

  const handleFilesSelected = async (fileList) => {
    if (!fileList || fileList.length === 0 || !setUploadedFiles || submitting) return;
    setUploadError('');

    const rejectedMessages = [];
    const nextFiles = [];

    for (const file of Array.from(fileList)) {
      if (file.size === 0) {
        rejectedMessages.push(t('nodes.dialog.upload.errors.empty', { name: file.name }));
        continue;
      }
      if (file.size > MAX_NODE_UPLOAD_FILE_BYTES) {
        rejectedMessages.push(t('nodes.dialog.upload.errors.tooLarge', { name: file.name }));
        continue;
      }

      try {
        const buffer = await file.arrayBuffer();
        const bytes = new Uint8Array(buffer);
        if (isLikelyBinaryBytes(bytes)) {
          rejectedMessages.push(t('nodes.dialog.upload.errors.binary', { name: file.name }));
          continue;
        }
        const content = new TextDecoder('utf-8').decode(bytes);
        if (!content.trim()) {
          rejectedMessages.push(t('nodes.dialog.upload.errors.empty', { name: file.name }));
          continue;
        }
        fileCounterRef.current += 1;
        nextFiles.push({
          id: `${Date.now()}-${fileCounterRef.current}-${file.name}`,
          name: file.name,
          size: file.size,
          format: detectImportContentFormat(content, file.name),
          content
        });
      } catch {
        rejectedMessages.push(t('nodes.dialog.upload.errors.readFailed', { name: file.name }));
      }
    }

    if (nextFiles.length > 0) {
      setUploadedFiles((prev) => [...prev, ...nextFiles]);
    }
    if (rejectedMessages.length > 0) {
      setUploadError(rejectedMessages.join('；'));
    }
  };

  const handleFileInputChange = async (event) => {
    const files = event.target.files;
    await handleFilesSelected(files);
    event.target.value = '';
  };

  const handleDragOver = (event) => {
    event.preventDefault();
    event.stopPropagation();
    if (!submitting && !isDragging) {
      setIsDragging(true);
    }
  };

  const handleDragLeave = (event) => {
    event.preventDefault();
    event.stopPropagation();
    if (!event.currentTarget.contains(event.relatedTarget)) {
      setIsDragging(false);
    }
  };

  const handleDrop = async (event) => {
    event.preventDefault();
    event.stopPropagation();
    setIsDragging(false);
    if (submitting) return;
    await handleFilesSelected(event.dataTransfer?.files);
  };

  const handleRemoveFile = (fileId) => {
    if (submitting || !setUploadedFiles) return;
    setUploadedFiles((prev) => prev.filter((item) => item.id !== fileId));
  };

  const handleClearFiles = () => {
    if (submitting || !setUploadedFiles) return;
    setUploadedFiles([]);
    setUploadError('');
  };

  const handleDialogClose = () => {
    if (submitting) return;
    setIsDragging(false);
    setUploadError('');
    onClose();
  };

  return (
    <Dialog open={open} onClose={handleDialogClose} maxWidth="md" fullWidth PaperProps={{ sx: getNodeDialogPaperSx(theme, tokens) }}>
      <DialogTitle
        sx={{
          color: tokens.primaryText,
          bgcolor: tokens.mutedPanelSurface,
          borderBottom: '1px solid',
          borderColor: tokens.panelBorder
        }}
      >
        {isEdit ? t('nodes.dialog.editTitle') : t('nodes.dialog.addTitle')}
      </DialogTitle>
      <DialogContent dividers sx={{ bgcolor: 'transparent', borderColor: tokens.panelBorder }}>
        <Stack spacing={2} sx={{ mt: 1 }}>
          {!isEdit && (
            <Stack spacing={1.25}>
              <input
                ref={fileInputRef}
                type="file"
                multiple
                accept={ACCEPTED_NODE_FILE_EXTENSIONS}
                style={{ display: 'none' }}
                onChange={handleFileInputChange}
              />
              <Box
                role="button"
                tabIndex={submitting ? -1 : 0}
                onClick={() => !submitting && fileInputRef.current?.click()}
                onKeyDown={(e) => {
                  if (!submitting && (e.key === 'Enter' || e.key === ' ')) {
                    e.preventDefault();
                    fileInputRef.current?.click();
                  }
                }}
                onDragEnter={handleDragOver}
                onDragOver={handleDragOver}
                onDragLeave={handleDragLeave}
                onDrop={handleDrop}
                sx={{
                  px: 2,
                  py: 1.75,
                  borderRadius: 2,
                  border: '1.5px dashed',
                  borderColor: isDragging ? tokens.palette.primary.main : tokens.softBorder,
                  bgcolor: isDragging ? withAlpha(tokens.palette.primary.main, isDark ? 0.16 : 0.08) : tokens.nestedPanelSurface,
                  cursor: submitting ? 'not-allowed' : 'pointer',
                  opacity: submitting ? 0.6 : 1,
                  transition: 'all 0.18s ease',
                  textAlign: 'center',
                  '&:hover': submitting
                    ? {}
                    : {
                        borderColor: tokens.palette.primary.main,
                        bgcolor: withAlpha(tokens.palette.primary.main, isDark ? 0.12 : 0.05)
                      }
                }}
              >
                <Stack direction={{ xs: 'column', sm: 'row' }} spacing={1} alignItems="center" justifyContent="center">
                  <CloudUploadOutlinedIcon sx={{ fontSize: 22, color: tokens.palette.primary.main }} />
                  <Typography variant="body2" fontWeight={600} sx={{ color: tokens.primaryText }}>
                    {isDragging ? t('nodes.dialog.upload.dropActive') : t('nodes.dialog.upload.dropPrompt')}
                  </Typography>
                </Stack>
                <Typography variant="caption" sx={{ display: 'block', mt: 0.5, color: tokens.secondaryText }}>
                  {t('nodes.dialog.upload.dropHint')}
                </Typography>
              </Box>

              {uploadError && (
                <Alert severity="warning" onClose={() => setUploadError('')} sx={{ py: 0.25 }}>
                  {uploadError}
                </Alert>
              )}

              {uploadedFiles.length > 0 && (
                <Box
                  sx={{
                    p: 1.25,
                    borderRadius: 2,
                    bgcolor: tokens.nestedPanelSurface,
                    border: '1px solid',
                    borderColor: tokens.softBorder
                  }}
                >
                  <Stack direction="row" alignItems="center" justifyContent="space-between" sx={{ mb: 1 }}>
                    <Typography variant="caption" fontWeight={600} sx={{ color: tokens.secondaryText }}>
                      {t('nodes.dialog.upload.selectedCount', { count: uploadedFiles.length })}
                    </Typography>
                    <Button size="small" color="inherit" disabled={submitting} onClick={handleClearFiles} sx={{ minWidth: 'auto', py: 0 }}>
                      {t('nodes.dialog.upload.clearAll')}
                    </Button>
                  </Stack>
                  <Stack direction="row" spacing={0.75} flexWrap="wrap" useFlexGap>
                    {uploadedFiles.map((file) => (
                      <Chip
                        key={file.id}
                        size="small"
                        variant="outlined"
                        color={FORMAT_CHIP_COLOR[file.format] || 'default'}
                        icon={<InsertDriveFileOutlinedIcon fontSize="small" />}
                        label={`${file.name} (${formatImportFileSize(file.size)}) · ${getFormatLabel(file.format)}`}
                        onDelete={submitting ? undefined : () => handleRemoveFile(file.id)}
                        sx={{ maxWidth: '100%', '& .MuiChip-label': { overflow: 'hidden', textOverflow: 'ellipsis' } }}
                      />
                    ))}
                  </Stack>
                </Box>
              )}
            </Stack>
          )}
          <TextField
            fullWidth
            multiline
            rows={4}
            label={t('nodes.dialog.fields.link')}
            value={nodeForm.link}
            onChange={(e) => setNodeForm({ ...nodeForm, link: e.target.value })}
            placeholder={t('nodes.dialog.fields.linkPlaceholder')}
            disabled={submitting}
            sx={fieldControlSx}
          />
          {isEdit && (
            <Stack spacing={1.5}>
              <Stack direction={{ xs: 'column', sm: 'row' }} spacing={1.5}>
                <TextField
                  fullWidth
                  label={t('nodes.dialog.fields.remarkName')}
                  value={nodeForm.name}
                  onChange={(e) => setNodeForm({ ...nodeForm, name: e.target.value })}
                  helperText={t('nodes.dialog.fields.remarkNameHelper')}
                  sx={fieldControlSx}
                />
                <TextField
                  select
                  fullWidth
                  label={t('nodes.dialog.fields.nameMode')}
                  value={nodeForm.nameMode || 'link'}
                  onChange={(e) => setNodeForm({ ...nodeForm, nameMode: e.target.value })}
                  SelectProps={{ native: true }}
                  helperText={t('nodes.dialog.fields.nameModeHelper')}
                  sx={fieldControlSx}
                >
                  <option value="link">{t('nodes.dialog.fields.nameModeLink')}</option>
                  <option value="remark">{t('nodes.dialog.fields.nameModeRemark')}</option>
                </TextField>
              </Stack>
              <Typography variant="caption" sx={{ color: tokens.secondaryText }}>
                {t('nodes.dialog.fields.nameModeNotice')}
              </Typography>
            </Stack>
          )}
          <SearchableNodeSelect
            nodes={proxyNodeOptions}
            loading={loadingProxyNodes}
            value={nodeForm.dialerProxyName}
            onChange={(newValue) => {
              const name = typeof newValue === 'string' ? newValue : newValue?.Name || '';
              setNodeForm({ ...nodeForm, dialerProxyName: name });
            }}
            displayField="Name"
            valueField="Name"
            label={t('nodes.dialog.fields.dialerProxy')}
            placeholder={t('nodes.dialog.fields.dialerProxyPlaceholder')}
            helperText={t('nodes.dialog.fields.dialerProxyHelper')}
            freeSolo={true}
            limit={50}
            onFocus={onFetchProxyNodes}
            sx={fieldControlSx}
          />
          <Autocomplete
            freeSolo
            options={groupOptions}
            value={nodeForm.group}
            onChange={(e, newValue) => setNodeForm({ ...nodeForm, group: newValue || '' })}
            onInputChange={(e, newValue) => setNodeForm({ ...nodeForm, group: newValue || '' })}
            sx={fieldControlSx}
            renderInput={(params) => (
              <TextField
                {...params}
                label={t('nodes.dialog.fields.group')}
                placeholder={t('nodes.dialog.fields.groupPlaceholder')}
                sx={fieldControlSx}
              />
            )}
          />
          {/* 标签选择 */}
          <Autocomplete
            multiple
            options={tagOptions || []}
            value={nodeForm.tags || []}
            onChange={(e, newValue) => setNodeForm({ ...nodeForm, tags: newValue })}
            getOptionLabel={(option) => option.name || option}
            isOptionEqualToValue={(option, val) => option.name === (val.name || val)}
            renderOption={(props, option) => {
              const { key, ...otherProps } = props;
              return (
                <li key={key} {...otherProps}>
                  <Box
                    sx={{
                      width: 12,
                      height: 12,
                      borderRadius: '50%',
                      backgroundColor: option.color || tokens.palette.primary.main,
                      mr: 1,
                      flexShrink: 0
                    }}
                  />
                  {option.name}
                </li>
              );
            }}
            renderTags={(val, getTagProps) =>
              val.map((option, index) => {
                const { key, ...tagProps } = getTagProps({ index });
                return (
                  <Chip
                    key={key}
                    label={option.name || option}
                    size="small"
                    sx={getNodeColorChipSx(theme, tokens, option.color || theme.palette.primary.main, { deletable: true })}
                    {...tagProps}
                  />
                );
              })
            }
            sx={fieldControlSx}
            renderInput={(params) => (
              <TextField
                {...params}
                label={t('nodes.dialog.fields.tags')}
                placeholder={t('nodes.dialog.fields.tagsPlaceholder')}
                sx={fieldControlSx}
              />
            )}
          />
        </Stack>
      </DialogContent>
      <DialogActions sx={{ bgcolor: tokens.mutedPanelSurface, borderTop: '1px solid', borderColor: tokens.panelBorder }}>
        <Button onClick={handleDialogClose} disabled={submitting}>
          {t('common.close')}
        </Button>
        <Button
          variant="contained"
          onClick={onSubmit}
          disabled={submitting}
          startIcon={submitting ? <CircularProgress size={16} color="inherit" /> : null}
        >
          {submitting ? t('nodes.dialog.upload.submitting') : t('common.confirm')}
        </Button>
      </DialogActions>
    </Dialog>
  );
}

NodeDialog.propTypes = {
  open: PropTypes.bool.isRequired,
  isEdit: PropTypes.bool.isRequired,
  nodeForm: PropTypes.shape({
    name: PropTypes.string,
    nameMode: PropTypes.string,
    link: PropTypes.string,
    dialerProxyName: PropTypes.string,
    group: PropTypes.string,
    mergeMode: PropTypes.string,
    tags: PropTypes.array
  }).isRequired,
  setNodeForm: PropTypes.func.isRequired,
  uploadedFiles: PropTypes.arrayOf(
    PropTypes.shape({
      id: PropTypes.string.isRequired,
      name: PropTypes.string.isRequired,
      size: PropTypes.number.isRequired,
      format: PropTypes.string.isRequired,
      content: PropTypes.string.isRequired
    })
  ),
  setUploadedFiles: PropTypes.func,
  submitting: PropTypes.bool,
  groupOptions: PropTypes.array.isRequired,
  proxyNodeOptions: PropTypes.array.isRequired,
  loadingProxyNodes: PropTypes.bool.isRequired,
  tagOptions: PropTypes.array,
  onClose: PropTypes.func.isRequired,
  onSubmit: PropTypes.func.isRequired,
  onFetchProxyNodes: PropTypes.func.isRequired
};
