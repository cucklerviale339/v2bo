import React, { useEffect, useRef, useMemo, useState } from 'react';
import { Select, Spin, message } from 'antd';
import { apiGet } from '../lib/api';
export function splitList(value: any): string[] {
  if (Array.isArray(value)) return value.map((item) => String(item).trim()).filter(Boolean);
  return String(value || '')
    .split(/[\n,]+/)
    .map((item) => item.trim())
    .filter((item, index, arr) => !!item && arr.indexOf(item) === index);
}

export function splitLines(value: any): string[] {
  const values = Array.isArray(value) ? value : String(value || '').split(/\r?\n/);
  return values.map((item) => String(item).trim()).filter(Boolean);
}

type UserLookupOption = {
  value: string;
  label: string;
  email?: string;
};

function mergeUserLookupOptions(current: UserLookupOption[], rows: any): UserLookupOption[] {
  const next = new Map(current.map((item) => [item.value, item]));
  (Array.isArray(rows) ? rows : []).forEach((row: any) => {
    const id = String(row?.id || '').trim();
    const email = String(row?.email || '').trim();
    if (!/^[1-9]\d*$/.test(id) || !email) return;
    next.set(id, { value: id, label: `${email}（ID: ${id}）`, email });
  });
  return Array.from(next.values());
}

export function UserEmailSelect({
  value,
  onChange,
  id,
  selectionOnly = false,
}: {
  value?: any;
  onChange?: (value: string[]) => void;
  id?: string;
  selectionOnly?: boolean;
}) {
  const selectedIDs = splitList(value);
  const selectedKey = selectedIDs.join(',');
  const [options, setOptions] = useState<UserLookupOption[]>([]);
  const [searchResultIDs, setSearchResultIDs] = useState<string[]>([]);
  const [searching, setSearching] = useState(false);
  const [searchAttempted, setSearchAttempted] = useState(false);
  const [searchFailed, setSearchFailed] = useState(false);
  const [pickerOpen, setPickerOpen] = useState(false);
  const searchTimer = useRef<ReturnType<typeof window.setTimeout> | null>(null);
  const searchSequence = useRef(0);
  const hydratedIDs = useRef(new Set<string>());

  useEffect(() => {
    if (!selectedKey) return;
    let active = true;
    // The lookup API accepts at most 100 IDs; keep large fixed rosters within that limit.
    const missing = selectedIDs.filter((item) => !hydratedIDs.current.has(item));
    void (async () => {
      for (let start = 0; active && start < missing.length; start += 100) {
        const batch = missing.slice(start, start + 100);
        try {
          const res = await apiGet('/user/lookup', { ids: batch.join(',') });
          if (!active) return;
          batch.forEach((item) => hydratedIDs.current.add(item));
          setOptions((current) => mergeUserLookupOptions(current, res?.data));
        } catch {
          return;
        }
      }
    })();
    return () => {
      active = false;
    };
  }, [selectedKey]);

  useEffect(
    () => () => {
      if (searchTimer.current !== null) window.clearTimeout(searchTimer.current);
    },
    [],
  );

  const selectOptions = useMemo(() => {
    const known = new Map(options.map((item) => [item.value, item]));
    const next = new Map<string, UserLookupOption>();
    [...searchResultIDs, ...selectedIDs].forEach((id) => {
      if (next.has(id)) return;
      next.set(id, known.get(id) || { value: id, label: `用户 ID: ${id}` });
    });
    return Array.from(next.values());
  }, [options, searchResultIDs, selectedKey]);

  const search = (raw: string) => {
    if (searchTimer.current !== null) window.clearTimeout(searchTimer.current);
    const keyword = raw.trim();
    const sequence = ++searchSequence.current;
    setSearchFailed(false);
    setSearchResultIDs([]);
    if (!keyword) {
      setSearching(false);
      setSearchAttempted(false);
      return;
    }

    setSearchAttempted(true);
    searchTimer.current = window.setTimeout(async () => {
      setSearching(true);
      try {
        const params = /^[1-9]\d*$/.test(keyword) ? { ids: keyword } : { keyword, limit: 20 };
        const res = await apiGet('/user/lookup', params);
        if (sequence !== searchSequence.current) return;
        const resultOptions = mergeUserLookupOptions([], res?.data);
        setOptions((current) => mergeUserLookupOptions(current, res?.data));
        setSearchResultIDs(resultOptions.map((item) => item.value));
      } catch {
        if (sequence === searchSequence.current) setSearchFailed(true);
      } finally {
        if (sequence === searchSequence.current) setSearching(false);
      }
    }, 350);
  };

  return (
    <Select
      id={id}
      className={selectionOnly ? 'investigation-roster-select' : undefined}
      mode={selectionOnly ? 'multiple' : 'tags'}
      allowClear
      showSearch
      filterOption={
        selectionOnly
          ? (_, option) =>
              !!option && searchResultIDs.includes(option.value) && !selectedIDs.includes(option.value)
          : false
      }
      open={selectionOnly ? pickerOpen : undefined}
      onOpenChange={selectionOnly ? setPickerOpen : undefined}
      onSelect={selectionOnly ? () => setPickerOpen(false) : undefined}
      tokenSeparators={[',', '，']}
      value={selectedIDs}
      options={selectOptions}
      loading={searching}
      maxTagCount={selectionOnly ? undefined : 'responsive'}
      placeholder="输入邮箱搜索，或输入用户ID"
      onSearch={search}
      onChange={(values) => {
        const items = splitList(values);
        const optionByEmail = new Map(
          options.filter((item) => item.email).map((item) => [String(item.email).toLowerCase(), item.value]),
        );
        const ids: string[] = [];
        let invalid = false;
        items.forEach((item) => {
          if (/^[1-9]\d*$/.test(item)) {
            ids.push(item);
            return;
          }
          const matchedID = optionByEmail.get(item.toLowerCase());
          if (matchedID) ids.push(matchedID);
          else invalid = true;
        });
        if (invalid) message.warning('邮箱需要从检索结果中选择');
        onChange?.(Array.from(new Set(ids)));
      }}
      notFoundContent={
        searching ? (
          <Spin size="small" />
        ) : searchFailed ? (
          '检索失败'
        ) : searchAttempted ? (
          '未找到用户'
        ) : (
          '输入邮箱或用户ID'
        )
      }
    />
  );
}
