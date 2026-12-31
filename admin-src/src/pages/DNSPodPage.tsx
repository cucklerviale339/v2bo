import React, { useEffect, useMemo, useRef, useState } from 'react';
import {
  Alert, Button, Form, Grid, Input, InputNumber, Modal, Popconfirm, Segmented, Select, Space, Spin, Switch, Table, Tag, Tooltip, message,
} from 'antd';
import {
  ArrowLeftOutlined, CloudServerOutlined, PlusOutlined, ReloadOutlined, SearchOutlined, SettingOutlined,
} from '@ant-design/icons';
import { apiGet, apiJsonPost, apiPost, getAdminPath } from '../lib/api';
import {
  defaultHuaweiLine, huaweiDNSPath, huaweiLineGroups, huaweiLineLabel, huaweiLineOptions, huaweiNeedsRefresh,
  huaweiPayload, huaweiRecordsForFilter, huaweiRecordTypes, huaweiReference, huaweiTime, huaweiValueHint,
  matchesHuaweiLine, maxHuaweiTTL, type HuaweiChange, type HuaweiConfig, type HuaweiLineGroup, type HuaweiLineOption,
} from '../lib/huaweiDNS';
import HuaweiDNSSettings from './HuaweiDNSSettings';

type DNSConfigStatus = HuaweiConfig & {
  secret_id_masked?: string;
  edition?: 'international' | 'china';
  auth_type?: 'tc3' | 'token';
  environment_overrides?: string[];
};

const editionOptions = [
  { label: 'DNSPod 国际版', value: 'international' },
  { label: 'DNSPod 中国版', value: 'china' },
];

const authTypeOptions = [
  { label: 'DNSPod 国际版 API Token', value: 'token' },
  { label: '腾讯云 API 3.0', value: 'tc3' },
];

function editionLabel(edition?: string) {
  return edition === 'china' ? 'DNSPod 中国版' : 'DNSPod 国际版';
}

function authTypeLabel(authType?: string) {
  return authType === 'token' ? 'Token API' : 'API 3.0';
}

type DomainRow = {
  id: number | string;
  name: string;
  status: string;
  dnsStatus: string;
  grade: string;
  gradeTitle: string;
  recordCount: number;
  effectiveDNS: string[];
  updatedOn: string;
  raw: any;
};

type RecordRow = {
  id: number | string;
  version?: string;
  readOnly?: string;
  name: string;
  type: string;
  value: string;
  line: string;
  lineId: string;
  status: string;
  ttl: number;
  mx: number;
  weight?: number;
  updatedOn: string;
  raw: any;
};

type LineOption = { label: string; value: string; lineName: string };

type HuaweiLinePickerProps = {
  id?: string;
  value?: string;
  onChange?: (value: string | undefined) => void;
  lines: HuaweiLineOption[];
  initialGroup: HuaweiLineGroup;
  loading: boolean;
  locked: boolean;
};

function HuaweiLinePicker({ id, value, onChange, lines, initialGroup, loading, locked }: HuaweiLinePickerProps) {
  const form = Form.useFormInstance();
  const [pendingGroup, setPendingGroup] = useState(initialGroup);
  const selected = lines.find(line => line.value === value);
  if (locked) return <Input id={id} readOnly value={huaweiLineLabel(selected, value)} />;

  const group = selected?.group ?? pendingGroup;
  const groups = huaweiLineGroups.filter(item => lines.some(line => line.group === item.value));
  const choices = lines.filter(line => line.group === group);
  const placeholders = { isp: '选择运营商或省级运营商', region: '选择国家、地区或省份', other: '选择其他线路' };
  return <div className="dns-line-picker">
    <Segmented block aria-label="线路类别" value={group} options={groups}
      onChange={(next: HuaweiLineGroup) => {
        setPendingGroup(next);
        // Switching categories clears the previous choice before the user picks a new line.
        form.setFieldValue('record_line_id', next === 'default' ? defaultHuaweiLine.value : undefined);
      }} />
    {group !== 'default' && <Select key={group} id={id} value={value} onChange={onChange}
      showSearch loading={loading} options={choices} placeholder={placeholders[group]}
      filterOption={matchesHuaweiLine} />}
  </div>;
}

const lineNameTranslations: Record<string, string> = {
  default: '默认',
  global: '全球',
  worldwide: '全球',
  china: '中国',
  domestic: '中国大陆',
  mainland: '中国大陆',
  oversea: '海外',
  overseas: '海外',
  'china mobile': '中国移动',
  'china unicom': '中国联通',
  'china telecom': '中国电信',
  'china education': '中国教育网',
  'china education network': '中国教育网',
  cmcc: '中国移动',
  cucc: '中国联通',
  ctcc: '中国电信',
  cernet: '中国教育网',
  mobile: '移动',
  unicom: '联通',
  telecom: '电信',
  education: '教育网',
  asia: '亚洲',
  europe: '欧洲',
  africa: '非洲',
  oceania: '大洋洲',
  'north america': '北美洲',
  'south america': '南美洲',
  'middle east': '中东',
  'hong kong': '中国香港',
  macao: '中国澳门',
  macau: '中国澳门',
  taiwan: '中国台湾',
};

const regionDisplayNames = typeof Intl !== 'undefined' && typeof Intl.DisplayNames === 'function'
  ? new Intl.DisplayNames(['zh-CN'], { type: 'region' })
  : null;

function localizeDNSPodLine(name: string, lineId = '') {
  const rawName = String(name || '').trim();
  const rawID = String(lineId || '').trim();
  const translated = lineNameTranslations[rawName.toLowerCase()] || lineNameTranslations[rawID.toLowerCase()];
  if (translated) return translated;

  const regionCode = /^[a-z]{2}$/i.test(rawID) ? rawID : (/^[a-z]{2}$/i.test(rawName) ? rawName : '');
  if (regionCode && regionDisplayNames) {
    const localized = regionDisplayNames.of(regionCode.toUpperCase());
    if (localized && localized.toUpperCase() !== regionCode.toUpperCase()) return localized;
  }
  return rawName || rawID || '默认';
}

function field(row: any, ...keys: string[]) {
  for (const key of keys) {
    if (row?.[key] !== undefined && row?.[key] !== null) return row[key];
  }
  return undefined;
}

function normalizeDomain(row: any, huawei: boolean): DomainRow {
  return {
    id: huawei ? row.id : Number(field(row, 'DomainId', 'domain_id', 'id') || 0),
    name: String(field(row, 'Name', 'name') || ''),
    status: String(field(row, 'Status', 'status') || ''),
    dnsStatus: String(field(row, 'DNSStatus', 'dns_status') || ''),
    grade: String(field(row, 'Grade', 'grade') || 'DP_FREE'),
    gradeTitle: huawei ? '华为云国际版 · 公网域名' : String(field(row, 'GradeTitle', 'grade_title') || ''),
    recordCount: Number(field(row, 'RecordCount', 'record_count', 'record_num') || 0),
    effectiveDNS: field(row, 'EffectiveDNS', 'effective_dns') || [],
    updatedOn: huawei ? huaweiTime(row.updated_at) : String(field(row, 'UpdatedOn', 'updated_on') || ''),
    raw: row,
  };
}

function normalizeRecord(row: any, huawei: boolean): RecordRow {
  if (huawei) return {
    id: row.id, version: row.version, readOnly: row.read_only, name: row.name, type: row.type,
    value: row.alias_target?.resource_domain_name || (row.records || []).join('\n'),
    line: row.line, lineId: row.line, status: row.status, ttl: row.ttl,
    weight: row.weight ?? undefined, mx: 0, updatedOn: huaweiTime(row.updated_at), raw: row,
  };
  const weight = field(row, 'Weight', 'weight');
  return {
    id: Number(field(row, 'RecordId', 'record_id', 'id') || 0),
    name: String(field(row, 'Name', 'name') || '@'),
    type: String(field(row, 'Type', 'type') || ''),
    value: String(field(row, 'Value', 'value') || ''),
    line: String(field(row, 'Line', 'line') || '默认'),
    lineId: String(field(row, 'LineId', 'line_id') || ''),
    status: String(field(row, 'Status', 'status') || ''),
    ttl: Number(field(row, 'TTL', 'ttl') || 600),
    mx: Number(field(row, 'MX', 'mx') || 0),
    weight: weight === undefined || weight === null ? undefined : Number(weight),
    updatedOn: String(field(row, 'UpdatedOn', 'updated_on') || ''),
    raw: row,
  };
}

function flattenLines(lines: any[], prefix = ''): LineOption[] {
  const result: LineOption[] = [];
  (lines || []).forEach((line) => {
    const lineName = String(field(line, 'LineName', 'line_name', 'name') || '默认');
    const lineId = String(field(line, 'LineId', 'line_id', 'id') || lineName);
    const localizedName = localizeDNSPodLine(lineName, lineId);
    const label = prefix ? `${prefix} / ${localizedName}` : localizedName;
    result.push({ label, value: lineId, lineName });
    const children = field(line, 'SubGroup', 'sub_group');
    if (Array.isArray(children) && children.length) result.push(...flattenLines(children, label));
  });
  return result.filter((item, index, all) => all.findIndex((other) => other.value === item.value) === index);
}

function existingRecordLineOptions(records: RecordRow[], authType?: string): LineOption[] {
  return records.map((record) => {
    const lineName = String(record.line || '').trim();
    const lineId = String(record.lineId || '').trim();
    const normalizedName = lineName.toLowerCase();
    let value = lineId;
    if (!value || value === '0' || (authType === 'token' && value === '0=0')) {
      if (normalizedName === 'default' || normalizedName === '默认') value = authType === 'token' ? 'default' : '0=0';
      else if (/^[a-z]{2}$/i.test(lineName)) value = lineName.toUpperCase();
      else value = lineName;
    }
    return { label: localizeDNSPodLine(lineName, value), value, lineName };
  }).filter((item) => item.value && item.lineName)
    .filter((item, index, all) => all.findIndex((other) => other.value === item.value) === index);
}

function mergeLineOptions(...groups: LineOption[][]) {
  return groups.flat().filter((item, index, all) => all.findIndex((other) => other.value === item.value) === index);
}

function statusTag(status: string, enabledText = '正常') {
  const normalized = String(status || '').toUpperCase();
  if (['ENABLE', 'ENABLED', 'DNSDONE', 'NORMAL', 'ACTIVE'].includes(normalized)) return <Tag color="success">{enabledText}</Tag>;
  if (normalized.startsWith('PENDING_')) return <Tag color="processing">处理中</Tag>;
  if (normalized === 'ERROR') return <Tag color="error">异常</Tag>;
  if (['DISABLE', 'DISABLED', 'PAUSE'].includes(normalized)) return <Tag>已暂停</Tag>;
  if (!normalized) return <Tag>未知</Tag>;
  return <Tag color="warning">{status}</Tag>;
}

export default function DNSPodPage({ readOnly = false }: { readOnly?: boolean } = {}) {
  const preference = 'forest_dns_provider_' + getAdminPath();
  const [provider, setProvider] = useState(() => localStorage.getItem(preference) === 'huawei' ? 'huawei' : 'dnspod');
  return <div className="legacy-page dnspod-page">
    <div className="content-heading dnspod-heading">
      <span>域名解析</span>
      <Segmented value={provider} options={[{ label: 'DNSPod', value: 'dnspod' }, { label: '华为云国际版', value: 'huawei' }]}
        onChange={(value) => { setProvider(String(value)); localStorage.setItem(preference, String(value)); }} />
    </div>
    <DNSProviderPanel key={provider} huawei={provider === 'huawei'} readOnly={readOnly} />
  </div>;
}

// Switching providers remounts the panel to isolate credentials, domain IDs,
// in-flight requests and any open record editor.
function DNSProviderPanel({ readOnly, huawei }: { readOnly: boolean; huawei: boolean }) {
  const screens = Grid.useBreakpoint();
  const narrow = screens.md === false;
  const base = huawei ? huaweiDNSPath : '/dns';
  const providerName = huawei ? '华为云国际版' : 'DNSPod';
  const [config, setConfig] = useState<DNSConfigStatus>({ configured: false });
  const [configLoading, setConfigLoading] = useState(true);
  const [loadError, setLoadError] = useState('');
  const [settingsOpen, setSettingsOpen] = useState(false);
  const [settingsSaving, setSettingsSaving] = useState(false);
  const [domains, setDomains] = useState<DomainRow[]>([]);
  const [domainsLoading, setDomainsLoading] = useState(false);
  const [domainKeyword, setDomainKeyword] = useState('');
  const [domainQuery, setDomainQuery] = useState('');
  const [domainPage, setDomainPage] = useState(1);
  const [domainPageSize, setDomainPageSize] = useState(20);
  const [domainTotal, setDomainTotal] = useState(0);
  const [selectedDomain, setSelectedDomain] = useState<DomainRow | null>(null);
  const [records, setRecords] = useState<RecordRow[]>([]);
  const [recordsLoading, setRecordsLoading] = useState(false);
  const [recordKeyword, setRecordKeyword] = useState('');
  const [recordQuery, setRecordQuery] = useState('');
  const [searchBy, setSearchBy] = useState('name');
  const [recordTypeFilter, setRecordTypeFilter] = useState('');
  const [lineFilter, setLineFilter] = useState<HuaweiLineGroup | 'all'>('all');
  const [huaweiLines, setHuaweiLines] = useState<HuaweiLineOption[]>([defaultHuaweiLine]);
  const huaweiLinesById = useMemo(() => new Map(huaweiLines.map(line => [line.value, line])), [huaweiLines]);
  const filterLocally = huawei && lineFilter !== 'all';
  const [recordPage, setRecordPage] = useState(1);
  const [recordPageSize, setRecordPageSize] = useState(20);
  const [recordTotal, setRecordTotal] = useState(0);
  const [recordTypes, setRecordTypes] = useState<string[]>([]);
  const [lineOptions, setLineOptions] = useState<LineOption[]>([]);
  const [lineWarning, setLineWarning] = useState('');
  const [linesLoading, setLinesLoading] = useState(false);
  const [editingRecord, setEditingRecord] = useState<RecordRow | null | undefined>(undefined);
  const [recordSaving, setRecordSaving] = useState(false);
  const domainsRequest = useRef(0);
  const recordsRequest = useRef(0);
  const recordsAbort = useRef<AbortController>();
  const [refreshKey, setRefreshKey] = useState(0);
  const refreshAttempts = useRef(0);
  const lastChange = useRef<HuaweiChange>();
  const [settingsForm] = Form.useForm();
  const [recordForm] = Form.useForm();
  const watchedRecordType = Form.useWatch('record_type', recordForm);
  const watchedAuthType = Form.useWatch('auth_type', settingsForm);
  const visibleRecords = useMemo(() => filterLocally
    ? records.filter(record => (huaweiLinesById.get(record.lineId)?.group ?? 'other') === lineFilter)
    : records, [filterLocally, records, huaweiLinesById, lineFilter]);
  const displayedTotal = filterLocally ? visibleRecords.length : recordTotal;
  const pageOffset = (recordPage - 1) * recordPageSize;
  const pageRecords = filterLocally ? visibleRecords.slice(pageOffset, pageOffset + recordPageSize) : records;
  const queryPage = filterLocally ? 1 : recordPage;
  const querySize = filterLocally ? 100 : recordPageSize;

  const loadConfig = async () => {
    if (readOnly) { setConfigLoading(false); return; }
    setLoadError('');
    setConfigLoading(true);
    try {
      const response = await apiGet(base + '/config');
      setConfig(response.data || { configured: false });
    } catch (error: any) {
      setLoadError(error.message || '读取' + providerName + '配置失败');
    } finally {
      setConfigLoading(false);
    }
  };

  const loadDomains = async () => {
    if (!config.configured) return;
    const sequence = ++domainsRequest.current;
    setLoadError('');
    setDomainsLoading(true);
    try {
      const response = await apiGet(base + '/domain/list', {
        current: domainPage, page_size: domainPageSize, keyword: domainQuery,
      });
      if (sequence !== domainsRequest.current) return;
      setDomains((response.data || []).map((row: any) => normalizeDomain(row, huawei)));
      setDomainTotal(Number(response.total || 0));
    } catch (error: any) {
      if (sequence !== domainsRequest.current) return;
      setDomains([]);
      setDomainTotal(0);
      setLoadError(error.message || '加载域名失败');
    } finally {
      if (sequence === domainsRequest.current) setDomainsLoading(false);
    }
  };

  const loadRecords = async () => {
    if (!selectedDomain) return;
    const sequence = ++recordsRequest.current;
    recordsAbort.current?.abort();
    const controller = new AbortController();
    recordsAbort.current = controller;
    setLoadError('');
    setRecordsLoading(true);
    try {
      const readPage = (current: number, pageSize: number) => apiGet(base + '/record/list', {
        domain: selectedDomain.name,
        domain_id: selectedDomain.id,
        current,
        page_size: pageSize,
        keyword: recordQuery,
        record_type: recordTypeFilter,
        search_by: huawei ? searchBy : undefined,
      }, { signal: controller.signal });
      const response = filterLocally ? await huaweiRecordsForFilter(readPage) : await readPage(queryPage, querySize);
      if (sequence !== recordsRequest.current) return;
      setRecords((response.data || []).map((row: any) => normalizeRecord(row, huawei)));
      setRecordTotal(Number(response.total || 0));
      if (!filterLocally && recordPage > 1 && !response.data?.length) setRecordPage(Math.max(1, Math.ceil(Number(response.total || 0) / recordPageSize)));
    } catch (error: any) {
      if (sequence !== recordsRequest.current) return;
      setRecords([]);
      setRecordTotal(0);
      setLoadError(error.message || '加载解析记录失败');
    } finally {
      if (sequence === recordsRequest.current) setRecordsLoading(false);
    }
  };

  const loadRecordTypes = async (domain: DomainRow) => {
    try {
      const response = await apiGet('/dns/record/types', { domain_grade: domain.grade });
      setRecordTypes((response.data || []).map((item: any) => String(item)));
    } catch (error: any) {
      message.error(error.message || '加载记录类型失败');
      setRecordTypes([]);
    }
  };

  const loadRecordLines = async (recordType: string, currentLineId = '', currentLineName = '') => {
    if (!selectedDomain || !recordType) return;
    setLinesLoading(true);
    const defaultLine: LineOption = config.auth_type === 'token'
      ? { label: '默认', value: 'default', lineName: 'Default' }
      : { label: '默认', value: '0=0', lineName: '默认' };
    try {
      const response = await apiGet('/dns/record/lines', {
        domain: selectedDomain.name,
        domain_id: selectedDomain.id,
        domain_grade: selectedDomain.grade,
        record_type: recordType,
      });
      const loadedOptions = flattenLines(response.data || []);
      const options = mergeLineOptions(loadedOptions.length ? loadedOptions : [defaultLine], existingRecordLineOptions(records, config.auth_type));
      setLineOptions(options);
      let selected = currentLineId || recordForm.getFieldValue('record_line_id');
      if ((!selected || !options.some((item) => item.value === selected)) && currentLineName) {
        const normalizedLine = currentLineName.trim().toLowerCase();
        selected = options.find((item) => item.lineName.trim().toLowerCase() === normalizedLine || item.label.trim().toLowerCase() === normalizedLine)?.value;
      }
      if (!selected || !options.some((item) => item.value === selected)) selected = options[0]?.value;
      if (selected) recordForm.setFieldValue('record_line_id', selected);
    } catch (error: any) {
      const fallbackOptions = mergeLineOptions([defaultLine], existingRecordLineOptions(records, config.auth_type));
      setLineOptions(fallbackOptions);
      const normalizedLine = currentLineName.trim().toLowerCase();
      const selected = fallbackOptions.find((item) => item.lineName.trim().toLowerCase() === normalizedLine)?.value || defaultLine.value;
      recordForm.setFieldValue('record_line_id', selected);
      message.warning(`${error.message || '加载解析线路失败'}，已保留默认及现有线路选项`);
    } finally {
      setLinesLoading(false);
    }
  };

  useEffect(() => {
    loadConfig();
    return () => { domainsRequest.current++; recordsRequest.current++; };
  }, []);
  useEffect(() => { if (config.configured && !selectedDomain) loadDomains(); }, [config, domainPage, domainPageSize, domainQuery, selectedDomain]);
  useEffect(() => {
    if (selectedDomain) loadRecords();
    return () => { recordsRequest.current++; recordsAbort.current?.abort(); };
  }, [selectedDomain, filterLocally, queryPage, querySize, recordQuery, recordTypeFilter, searchBy, refreshKey]);
  useEffect(() => {
    if (!filterLocally || recordsLoading || linesLoading || loadError) return;
    const lastPage = Math.max(1, Math.ceil(displayedTotal / recordPageSize));
    if (recordPage > lastPage) setRecordPage(lastPage);
  }, [filterLocally, displayedTotal, recordPage, recordPageSize, recordsLoading, linesLoading, loadError]);
  useEffect(() => {
    if (!huawei || !selectedDomain || recordSaving || recordsLoading || editingRecord !== undefined) return;
    if (loadError || !huaweiNeedsRefresh(records, lastChange.current) || refreshAttempts.current >= 3) {
      lastChange.current = undefined;
      if (!records.some(row => row.status.startsWith('PENDING_'))) refreshAttempts.current = 0;
      return;
    }
    const timer = window.setTimeout(() => {
      refreshAttempts.current++;
      setRefreshKey(key => key + 1);
    }, 3000);
    return () => window.clearTimeout(timer);
  }, [records, recordSaving, recordsLoading, editingRecord, selectedDomain, loadError]);
  useEffect(() => {
    if (!huawei && editingRecord !== undefined && watchedRecordType) loadRecordLines(watchedRecordType, editingRecord?.lineId || '', editingRecord?.line || '');
  }, [watchedRecordType, editingRecord, selectedDomain]);

  useEffect(() => {
    if (!huawei || !selectedDomain) return;
    const ctrl = new AbortController();
    setHuaweiLines([defaultHuaweiLine]);
    setLineWarning('');
    setLinesLoading(true);
    apiGet(base + '/record/lines', huaweiReference(selectedDomain), { signal: ctrl.signal })
      .then((res) => {
        if (ctrl.signal.aborted) return;
        setHuaweiLines(huaweiLineOptions(res.data || []));
        if (res.unavailable?.length) setLineWarning('暂时无法读取' + res.unavailable.join('、') + '，已有线路仍会保留。');
      })
      .catch(() => {
        if (!ctrl.signal.aborted) setLineWarning('暂时无法读取线路，新建记录可使用默认线路。已有记录保留原线路。');
      })
      .finally(() => { if (!ctrl.signal.aborted) setLinesLoading(false); });
    return () => ctrl.abort();
  }, [selectedDomain]);

  const updateAccount = (next: DNSConfigStatus) => {
    domainsRequest.current++;
    recordsRequest.current++;
    setDomainsLoading(false);
    setRecordsLoading(false);
    setDomains([]);
    setLoadError('');
    setDomainTotal(0);
    setSelectedDomain(null);
    setDomainPage(1);
    setDomainKeyword('');
    setDomainQuery('');
    setConfig(next);
    setSettingsOpen(false);
  };

  const openSettings = () => {
    if (huawei) { setSettingsOpen(true); return; }
    settingsForm.resetFields();
    settingsForm.setFieldsValue({
      auth_type: config.configured ? (config.auth_type || 'tc3') : 'token',
      api_token: '',
      secret_id: '',
      secret_key: '',
      edition: config.edition || 'international',
      verify: true,
    });
    setSettingsOpen(true);
  };

  const saveSettings = async () => {
    setSettingsSaving(true);
    try {
      const values = await settingsForm.validateFields();
      const response = await apiPost('/dns/config/save', values);
      updateAccount(response.data || { configured: true });
      message.success('DNSPod 配置已保存');
    } catch (error: any) {
      if (!error?.errorFields) message.error(error.message || '保存 DNSPod 配置失败');
    } finally {
      setSettingsSaving(false);
    }
  };

  const testSettings = async () => {
    setSettingsSaving(true);
    try {
      const values = settingsForm.getFieldsValue();
      await apiPost('/dns/config/test', values);
      message.success('连接 DNSPod 成功');
    } catch (error: any) {
      message.error(error.message || '连接 DNSPod 失败');
    } finally {
      setSettingsSaving(false);
    }
  };

  const clearSettings = async () => {
    setSettingsSaving(true);
    try {
      const response = await apiPost('/dns/config/save', { clear: true });
      updateAccount(response.data || { configured: false });
      message.success('已清除 DNSPod 配置');
    } catch (error: any) {
      message.error(error.message || '清除 DNSPod 配置失败');
    } finally {
      setSettingsSaving(false);
    }
  };

  const enterDomain = (domain: DomainRow) => {
    recordsRequest.current++;
    refreshAttempts.current = 0;
    lastChange.current = undefined;
    setRecords([]);
    setRecordTotal(0);
    setSearchBy('name');
    setSelectedDomain(domain);
    setRecordKeyword('');
    setRecordQuery('');
    setRecordTypeFilter('');
    setLineFilter('all');
    setRecordPage(1);
    setRecordTypes(huawei ? huaweiRecordTypes : []);
    if (!huawei) loadRecordTypes(domain);
  };

  const newLineGroup = lineFilter !== 'all' && huaweiLines.some(line => line.group === lineFilter) ? lineFilter : 'default';

  const changeLineFilter = (next: HuaweiLineGroup | 'all') => {
    if (lineFilter === next) return;
    // A server page and the full set used for category filtering have different totals.
    if (lineFilter === 'all' || next === 'all') {
      setRecords([]);
      setRecordTotal(0);
      setRecordsLoading(true);
    }
    setRecordPage(1);
    setLineFilter(next);
  };

  const openRecord = (record?: RecordRow) => {
    setEditingRecord(record || null);
    if (!huawei) setLineOptions([]);
    recordForm.resetFields();
    recordForm.setFieldsValue(record ? {
      record_id: record.id,
      sub_domain: record.name,
      record_type: record.type,
      record_line_id: record.lineId,
      value: record.value,
      ttl: record.ttl,
      mx: record.mx,
      weight: record.weight,
    } : {
      sub_domain: '@',
      record_type: recordTypes[0] || 'A',
      ttl: huawei ? (config.ddns_ttl || 10) : 600,
      record_line_id: huawei && newLineGroup === 'default' ? defaultHuaweiLine.value : undefined,
      mx: 0,
    });
  };

  const changeHuaweiRecord = async (action: HuaweiChange['action'], body: object, record?: RecordRow | null) => {
    const operation = action === 'delete' ? 'delete' : action === 'edit' || action === 'create' ? 'save' : 'status';
    const response = await apiJsonPost(base + '/record/' + operation, body);
    const id = response?.data?.record_id;
    if (typeof id !== 'string' || !id || (record && id !== record.id) || !response?.data?.status) {
      throw new Error('无法确认本次变更，请刷新记录后核对，避免重复操作');
    }
    lastChange.current = { action, id, previous: record?.version };
    refreshAttempts.current = 0;
  };

  const saveRecord = async () => {
    if (!selectedDomain || recordSaving || readOnly || editingRecord === undefined || editingRecord?.readOnly) return;
    setRecordSaving(true);
    try {
      const values = await recordForm.validateFields();
      const selectedLine = lineOptions.find((item) => item.value === values.record_line_id);
      if (huawei) {
        const target = huaweiLinesById.get(values.record_line_id);
        if (!editingRecord && !target) throw new Error('请选择有效的解析线路');
        await changeHuaweiRecord(editingRecord ? 'edit' : 'create', huaweiPayload(selectedDomain, editingRecord, values), editingRecord);
        if (!editingRecord && filterLocally && target) {
          setRecordPage(1);
          setLineFilter(target.group);
        }
      } else await apiPost('/dns/record/save', {
        ...values,
        domain: selectedDomain.name,
        domain_id: selectedDomain.id,
        domain_grade: selectedDomain.grade,
        record_id: editingRecord?.id || 0,
        record_line: selectedLine?.lineName || editingRecord?.line || '默认',
      });
      setEditingRecord(undefined);
      message.success(huawei ? '华为云已受理记录变更' : editingRecord?.id ? '解析记录已更新' : '解析记录已添加');
      setRefreshKey(value => value + 1);
    } catch (error: any) {
      if (!error?.errorFields) message.error(error.message || '保存解析记录失败');
    } finally {
      setRecordSaving(false);
    }
  };

  const toggleRecord = async (record: RecordRow, enabled: boolean) => {
    if (!selectedDomain || recordSaving || readOnly || record.readOnly) return;
    setRecordSaving(true);
    try {
      if (huawei) {
        const status = enabled ? 'ENABLE' : 'DISABLE';
        await changeHuaweiRecord(status, { ...huaweiReference(selectedDomain, record), status }, record);
      } else await apiPost('/dns/record/status', {
        domain: selectedDomain.name,
        domain_id: selectedDomain.id,
        record_id: record.id,
        status: enabled ? 'ENABLE' : 'DISABLE',
      });
      message.success(huawei ? '华为云已受理状态变更' : enabled ? '解析记录已启用' : '解析记录已暂停');
      setRefreshKey(value => value + 1);
    } catch (error: any) {
      message.error(error.message || '修改记录状态失败');
    } finally {
      setRecordSaving(false);
    }
  };

  const deleteRecord = async (record: RecordRow) => {
    if (!selectedDomain || recordSaving || readOnly || record.readOnly) return;
    setRecordSaving(true);
    try {
      if (huawei) await changeHuaweiRecord('delete', huaweiReference(selectedDomain, record), record);
      else await apiPost('/dns/record/delete', { domain: selectedDomain.name, domain_id: selectedDomain.id, record_id: record.id });
      message.success(huawei ? '华为云已受理删除请求' : '解析记录已删除');
      setRefreshKey(value => value + 1);
    } catch (error: any) {
      message.error(error.message || '删除解析记录失败');
    } finally {
      setRecordSaving(false);
    }
  };

  const domainColumns = [
    {
      title: '域名', dataIndex: 'name', minWidth: 220,
      render: (name: string, row: DomainRow) => <a className="dnspod-domain-link" onClick={() => enterDomain(row)}>{name}</a>,
    },
    { title: '状态', dataIndex: 'status', width: 100, render: (value: string) => statusTag(value) },
    ...(!huawei ? [{
      title: 'DNS 状态', dataIndex: 'dnsStatus', width: 130,
      render: (value: string) => statusTag(value, 'DNS 正常'),
    },
    { title: '套餐', dataIndex: 'gradeTitle', width: 140, render: (value: string, row: DomainRow) => value || row.grade || '-' }] : []),
    { title: '记录数', dataIndex: 'recordCount', width: 100 },
    ...(huawei ? [{
      title: '描述', key: 'description', ellipsis: true,
      render: (_: any, row: DomainRow) => row.raw.description || '—',
    }] : [{
      title: 'DNS 服务器', dataIndex: 'effectiveDNS', minWidth: 260,
      render: (values: string[]) => <Tooltip title={(values || []).join('\n')}><span className="dnspod-muted-cell">{(values || []).join('、') || '-'}</span></Tooltip>,
    }]),
    { title: '更新时间', dataIndex: 'updatedOn', width: 190, render: (value: string) => value || '-' },
    { title: '操作', key: 'action', fixed: 'right' as const, align: 'right' as const, width: 90, render: (_: any, row: DomainRow) => <a onClick={() => enterDomain(row)}>管理解析</a> },
  ];

  const displayLine = (row: RecordRow) => huawei
    ? huaweiLineLabel(huaweiLinesById.get(row.lineId), row.lineId)
    : localizeDNSPodLine(row.line, row.lineId);
  const statusCell = (value: string, row: RecordRow) => row.readOnly ? statusTag(value) :
    <Switch size="small" aria-label={'启停 ' + row.name + ' ' + row.type} disabled={recordSaving || recordsLoading}
      checked={['ENABLE', 'ACTIVE'].includes(String(value).toUpperCase())} onChange={(checked) => toggleRecord(row, checked)} />;
  const recordColumns = [
    ...(narrow ? [{
      title: '解析记录', key: 'record',
      render: (_: unknown, row: RecordRow) => <div className="dns-small-record">
        <strong>{row.name}</strong> <Tag>{row.type}</Tag>
        <div className="dns-record-values">{row.value || '—'}</div>
        <div>{displayLine(row)} · TTL {row.ttl} 秒{row.weight != null ? ' · 权重 ' + row.weight : ''}</div>
        {!huawei && row.type === 'MX' && <div>MX {row.mx}</div>}
        <div>{row.updatedOn}</div>
      </div>,
    }] : [
    { title: '主机记录', dataIndex: 'name', width: 125, render: (value: string) => <strong>{value || '@'}</strong> },
    { title: '类型', dataIndex: 'type', width: 86, render: (value: string) => <Tag>{value}</Tag> },
    { title: '线路', dataIndex: 'line', width: huawei ? 190 : 135, render: (_: any, row: RecordRow) => displayLine(row) },
    { title: '记录值', dataIndex: 'value', minWidth: 260, ellipsis: !huawei,
      render: (value: string) => huawei ? <div className="dns-record-values">{value || '—'}</div> : value },
    { title: 'TTL', dataIndex: 'ttl', width: 78 },
    huawei ? { title: '权重', dataIndex: 'weight', width: 80, render: (value?: number) => value ?? '—' } :
      { title: 'MX', dataIndex: 'mx', width: 80, render: (value: number, row: RecordRow) => row.type === 'MX' ? value : '-' },
    { title: '更新时间', dataIndex: 'updatedOn', width: 190, render: (value: string) => value || '-' },
    {
      title: '状态', dataIndex: 'status', width: 82, fixed: narrow ? undefined : 'right' as const,
      render: statusCell,
    },
    ]),
    {
      title: '操作', key: 'action', fixed: narrow ? undefined : 'right' as const, align: 'right' as const, width: narrow ? 108 : 125,
      render: (_: any, row: RecordRow) => <>
        {narrow && <div style={{ marginBottom: 10 }}>{statusCell(row.status, row)}</div>}
        {row.readOnly ? <span className="dns-read-only">{row.readOnly}</span> :
        recordSaving || recordsLoading ? '—' : <Space split={<span className="ant-divider ant-divider-vertical" />}>
        <a onClick={() => openRecord(row)}>编辑</a>
        <Popconfirm title={huawei ? '确认删除整个记录集？' : '确定删除这条解析记录吗？'}
          description={huawei ? `${row.name} · ${row.type} · ${displayLine(row)}，将删除全部 ${row.raw.records?.length || 0} 个记录值。` : '删除后将立即影响域名解析。'}
          okText="确认删除" okButtonProps={{ danger: true }} cancelText="取消" onConfirm={() => deleteRecord(row)}><a className="dnspod-danger-link">删除</a></Popconfirm>
      </Space>}</>,
    },
  ];

  const recordTypeOptions = recordTypes.map((type) => ({ label: type, value: type }));
  const isMX = !huawei && String(watchedRecordType || '').toUpperCase() === 'MX';

  return <>
    <Spin spinning={configLoading}>
      {loadError && <Alert className="legacy-alert" type="error" showIcon message={loadError}
        action={<Button onClick={() => !config.configured ? loadConfig() : selectedDomain ? loadRecords() : loadDomains()}>重试</Button>} />}
      {!configLoading && !readOnly && !config.configured && !loadError ? <Alert
        className="legacy-alert"
        type="warning"
        showIcon
        message={config.problem || '尚未配置' + providerName}
        description={huawei ? '可在账号设置中填写 AK 和 SK，或使用服务器环境变量。' : '可使用 DNSPod 国际版 ID,Token，或腾讯云 API 3.0 SecretId/SecretKey 管理域名与解析记录。'}
        action={<Button icon={<SettingOutlined />} onClick={openSettings}>立即配置</Button>}
      /> : null}

      <div className="block block-rounded">
        <div className="dnspod-account-bar">
          <div className="dnspod-account-copy">
            <CloudServerOutlined />
            <div>
              <div className="dnspod-account-title">{huawei ? '华为云国际版 · 公网 DNS' : editionLabel(config.edition) + ' ' + authTypeLabel(config.auth_type)}</div>
              <div className="dnspod-account-subtitle">
                {readOnly ? '未连接外部账号' : config.configured ? <>已配置 · {config.credential_masked || config.secret_id_masked || '凭证已配置'}{config.source === 'env' ? ' · 环境变量' : ''}{huawei ? ` · 新建 TTL ${config.ddns_ttl} 秒` : ''}</> : '等待配置账号凭证'}
              </div>
            </div>
          </div>
          {!readOnly && <Button icon={<SettingOutlined />} onClick={openSettings} disabled={recordSaving}>账号设置</Button>}
        </div>

        {selectedDomain ? <>
          <div className="dnspod-view-head">
            <div className="dnspod-view-title">
              <Button type="text" icon={<ArrowLeftOutlined />} disabled={recordSaving} onClick={() => { recordsRequest.current++; setSelectedDomain(null); }}>返回域名</Button>
              <span className="dnspod-view-divider" />
              <div><strong>{selectedDomain.name}</strong><span>{selectedDomain.gradeTitle || selectedDomain.grade}</span></div>
            </div>
            <Space wrap>
              {huawei && <Select aria-label="搜索字段" value={searchBy} options={[{ label: '主机记录', value: 'name' }, { label: '记录值', value: 'value' }]}
                onChange={value => { setSearchBy(value); setRecordPage(1); }} />}
              <Input
                allowClear
                value={recordKeyword}
                onClear={() => { setRecordPage(1); setRecordQuery(''); }}
                onChange={(event) => setRecordKeyword(event.target.value)}
                onPressEnter={() => { setRecordPage(1); setRecordQuery(recordKeyword.trim()); }}
                placeholder={huawei ? (searchBy === 'value' ? '搜索 IP 或记录值' : '搜索主机记录') : '搜索主机记录或记录值'}
                prefix={<SearchOutlined />}
                className="dnspod-search"
              />
              <Select allowClear value={recordTypeFilter || undefined} placeholder="全部类型" options={huawei ? [...recordTypeOptions, { label: 'SOA', value: 'SOA' }] : recordTypeOptions} onChange={(value) => { setRecordPage(1); setRecordTypeFilter(value || ''); }} className="dnspod-type-filter" />
              <Button onClick={() => { setRecordPage(1); setRecordQuery(recordKeyword.trim()); }}>搜索</Button>
              <Button icon={<ReloadOutlined />} onClick={loadRecords}>刷新</Button>
              <Button type="primary" icon={<PlusOutlined />} disabled={recordSaving || (huawei && selectedDomain.status !== 'ACTIVE')} onClick={() => openRecord()}>添加记录</Button>
            </Space>
          </div>
          {huawei && lineWarning && <Alert type="warning" message={lineWarning} showIcon banner />}
          {huawei && <div className="dns-line-filter">
            <Segmented aria-label="按解析线路筛选" value={lineFilter} disabled={linesLoading} block={narrow}
              options={[{ label: '全部', value: 'all' }, ...huaweiLineGroups]}
              onChange={changeLineFilter} />
          </div>}
          <Table
            className="forest-table dnspod-record-table"
            rowKey="id"
            loading={recordsLoading}
            dataSource={pageRecords}
            columns={recordColumns}
            scroll={narrow ? undefined : { x: huawei ? 1185 : 1130 }}
            locale={{ emptyText: recordsLoading ? null : loadError ? '未能加载记录，请重试' : '未找到匹配的记录' }}
            pagination={{
              current: recordPage, pageSize: recordPageSize, total: displayedTotal, showSizeChanger: true,
              showTotal: (total) => `共 ${total} 条记录`,
              onChange: (page, size) => { setRecordPage(page); setRecordPageSize(size); },
            }}
          />
        </> : <>
          <div className="dnspod-view-head">
            <div className="dnspod-view-title"><div><strong>全部域名</strong><span>{huawei ? '当前账号托管的公网域名' : '账号下已托管的 DNSPod 域名'}</span></div></div>
            <Space wrap>
              <Input
                disabled={readOnly}
                allowClear
                value={domainKeyword}
                onClear={() => { setDomainPage(1); setDomainQuery(''); }}
                onChange={(event) => setDomainKeyword(event.target.value)}
                onPressEnter={() => { setDomainPage(1); setDomainQuery(domainKeyword.trim()); }}
                placeholder="搜索域名"
                prefix={<SearchOutlined />}
                className="dnspod-search"
              />
              <Button disabled={readOnly} onClick={() => { setDomainPage(1); setDomainQuery(domainKeyword.trim()); }}>搜索</Button>
              <Button icon={<ReloadOutlined />} disabled={!config.configured} onClick={loadDomains}>刷新</Button>
            </Space>
          </div>
          <Table
            className="forest-table dnspod-domain-table"
            rowKey={(row) => row.id || row.name}
            loading={domainsLoading}
            dataSource={domains}
            columns={narrow ? [
              { title: '域名', key: 'name', render: (_: unknown, row: DomainRow) => <>
                <a className="dnspod-domain-link" onClick={() => enterDomain(row)}>{row.name}</a>
                <div className="dns-read-only">{row.recordCount} 条记录 · {row.updatedOn || '—'}</div>
              </> },
              { title: '状态', dataIndex: 'status', width: 90, render: (value: string) => statusTag(value) },
            ] : domainColumns}
            scroll={narrow ? undefined : { x: huawei ? 850 : 1350 }}
            locale={{ emptyText: loadError ? '未能加载域名，请重试' : readOnly ? '暂未连接外部账号' : config.configured ? '未找到匹配的域名' : '请先配置' + providerName + '账号' }}
            pagination={{
              current: domainPage, pageSize: domainPageSize, total: domainTotal, showSizeChanger: true,
              showTotal: (total) => `共 ${total} 个域名`,
              onChange: (page, size) => { setDomainPage(page); setDomainPageSize(size); },
            }}
          />
        </>}
      </div>
    </Spin>

    {huawei && settingsOpen && <HuaweiDNSSettings config={config} onClose={() => setSettingsOpen(false)} onSaved={updateAccount} />}
    <Modal
      title="DNSPod 账号设置"
      open={!huawei && settingsOpen}
      onCancel={() => setSettingsOpen(false)}
      footer={<div className="dnspod-settings-footer">
        <div>{config.configured && config.source !== 'env' ? <Popconfirm title="确定清除 DNSPod 凭证吗？" onConfirm={clearSettings}><Button danger>清除配置</Button></Popconfirm> : null}</div>
        <Space><Button onClick={testSettings} loading={settingsSaving}>测试连接</Button><Button type="primary" onClick={saveSettings} loading={settingsSaving}>保存</Button></Space>
      </div>}
      destroyOnHidden
    >
      {config.source === 'env' ? <Alert className="dnspod-modal-alert" type="warning" showIcon message="当前使用服务器环境变量中的 DNSPod 凭证" description={`后台填写的值不会生效。请先从服务环境中删除：${(config.environment_overrides || []).join('、') || 'DNSPOD 相关环境变量'}，然后重启服务。`} /> : null}
      <Form form={settingsForm} layout="vertical">
        <Form.Item name="auth_type" label="鉴权方式" rules={[{ required: true, message: '请选择鉴权方式' }]} extra="国际版控制台生成的 ID,Token 与腾讯云 SecretId/SecretKey 是两套独立凭证，不能混填">
          <Select
            options={authTypeOptions}
            onChange={(value) => {
              if (value === 'token') settingsForm.setFieldValue('edition', 'international');
            }}
          />
        </Form.Item>
        {watchedAuthType === 'token' ? <Form.Item
          name="api_token"
          label="API Token"
          preserve={false}
          rules={[
            { required: !(config.configured && config.auth_type === 'token'), message: '请输入 API Token' },
            { pattern: /^\s*[^,\s]+\s*,\s*[^,\s]+\s*$/, message: '格式应为 ID,Token，例如 123456,abcdef' },
          ]}
          extra={config.configured && config.auth_type === 'token' ? `当前：${config.credential_masked || '已配置'}，留空表示不修改` : '请填写 DNSPod 国际版控制台创建的完整 ID,Token'}
        >
          <Input.Password autoComplete="new-password" placeholder={config.configured && config.auth_type === 'token' ? '留空表示不修改' : '例如 123456,abcdef'} />
        </Form.Item> : <>
          <Form.Item name="edition" label="DNSPod 版本" rules={[{ required: true, message: '请选择 DNSPod 版本' }]} extra="国际版与中国版使用不同的 API 接入地址，密钥不能混用">
            <Select options={editionOptions} />
          </Form.Item>
          <Form.Item name="secret_id" label="SecretId" preserve={false} rules={[{ required: !(config.configured && config.auth_type === 'tc3'), message: '请输入 SecretId' }]} extra={config.configured && config.auth_type === 'tc3' ? `当前：${config.credential_masked || config.secret_id_masked || '已配置'}，留空表示不修改` : '在对应腾讯云账号的 API 密钥管理中创建'}>
            <Input autoComplete="off" placeholder={config.configured && config.auth_type === 'tc3' ? '留空表示不修改' : '请输入 DNSPod SecretId'} />
          </Form.Item>
          <Form.Item name="secret_key" label="SecretKey" preserve={false} rules={[{ required: !(config.configured && config.auth_type === 'tc3'), message: '请输入 SecretKey' }]} extra={config.configured && config.auth_type === 'tc3' ? '出于安全原因不会回显，留空表示不修改' : undefined}>
            <Input.Password autoComplete="new-password" placeholder={config.configured && config.auth_type === 'tc3' ? '留空表示不修改' : '请输入 DNSPod SecretKey'} />
          </Form.Item>
        </>}
        <Form.Item name="verify" label="保存前验证" valuePropName="checked"><Switch /></Form.Item>
      </Form>
    </Modal>

    <Modal
      title={(editingRecord?.id ? '编辑解析记录' : '添加解析记录') + (huawei ? ' · ' + selectedDomain?.name : '')}
      open={editingRecord !== undefined}
      closable={!recordSaving} maskClosable={!recordSaving} keyboard={!recordSaving}
      cancelButtonProps={{ disabled: recordSaving }}
      onCancel={() => setEditingRecord(undefined)}
      onOk={saveRecord}
      okText="保存"
      confirmLoading={recordSaving}
      width={760}
      destroyOnHidden
    >
      <Form form={recordForm} layout="vertical" className="modal-grid-form dnspod-record-form">
        <Form.Item name="sub_domain" label="主机记录" rules={[{ required: true, message: '请输入主机记录' }]} extra="根域名填写 @，泛解析填写 *">
          <Input placeholder="例如 www、@、*" />
        </Form.Item>
        <Form.Item name="record_type" label="记录类型" rules={[{ required: true, message: '请选择记录类型' }]}>
          <Select showSearch options={recordTypeOptions.length ? recordTypeOptions : [{ label: 'A', value: 'A' }]} />
        </Form.Item>
        <Form.Item name="record_line_id" label="解析线路" rules={[{ required: true, message: '请选择解析线路' }]}
          extra={huawei && editingRecord ? '已有记录保留原线路，其他线路请新建记录。' : undefined}>
          {huawei ? <HuaweiLinePicker lines={huaweiLines} initialGroup={newLineGroup} loading={linesLoading} locked={!!editingRecord} />
            : <Select showSearch optionFilterProp="label" loading={linesLoading} options={lineOptions}
              placeholder={linesLoading ? '正在读取解析线路' : '请选择解析线路'} />}
        </Form.Item>
        <Form.Item name="ttl" label="TTL" rules={[{ required: true, message: '请输入 TTL' }]}>
          <InputNumber min={1} max={huawei ? maxHuaweiTTL : undefined} precision={0} style={{ width: '100%' }} addonAfter="秒" />
        </Form.Item>
        <Form.Item name="value" label="记录值" rules={[{ required: true, whitespace: true, message: '请输入记录值' }]} className="dnspod-record-value"
          extra={huawei ? huaweiValueHint(watchedRecordType) : undefined}>
          <Input.TextArea autoSize={{ minRows: 2, maxRows: 8 }} placeholder={huawei ? '每行填写一个记录值' : '请输入记录值'} />
        </Form.Item>
        {isMX ? <Form.Item name="mx" label="MX 优先级" rules={[{ required: true, message: '请输入 MX 优先级' }]}>
          <InputNumber min={0} max={50} style={{ width: '100%' }} />
        </Form.Item> : null}
        <Form.Item name="weight" label="权重（选填）" extra={huawei ? '0 表示备用，1–1000 表示主用。编辑时留空保留原权重。' : undefined}>
          <InputNumber min={0} max={huawei ? 1000 : 100} precision={0} style={{ width: '100%' }} placeholder="支持权重的线路可填写" />
        </Form.Item>
      </Form>
    </Modal>
  </>;
}
