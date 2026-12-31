import React, { useState } from 'react';
import { Alert, Button, Form, Input, InputNumber, Modal, Popconfirm, Space, message } from 'antd';
import { apiJsonPost } from '../lib/api';
import { huaweiDNSPath, maxHuaweiTTL, type HuaweiConfig } from '../lib/huaweiDNS';

type Props = {
  config: HuaweiConfig;
  onClose: () => void;
  onSaved: (config: HuaweiConfig) => void;
};

export default function HuaweiDNSSettings({ config, onClose, onSaved }: Props) {
  const [form] = Form.useForm();
  const [pending, setPending] = useState<'test' | 'save' | 'clear'>();
  const locked = config.source === 'env';
  const needKeys = !locked && config.source !== 'config';
  const canSave = !locked || !config.ttl_env;

  const submit = async (action: 'test' | 'save' | 'clear') => {
    if (pending) return;
    setPending(action);
    try {
      let body: Record<string, unknown> = { clear: true };
      if (action !== 'clear') {
        const values = await form.validateFields();
        const ak = values.ak?.trim();
        const sk = values.sk?.trim();
        if (!locked && (!!ak !== !!sk || (needKeys && !ak))) throw new Error('请同时填写 AK 和 SK');
        body = {
          ...(!locked && ak ? { ak, sk } : {}),
          ...(!config.ttl_env ? { ddns_ttl: values.ddns_ttl } : {}),
        };
      }
      const response = await apiJsonPost(huaweiDNSPath + (action === 'test' ? '/config/test' : '/config/save'), body);
      if (action === 'test') {
        message.success('已验证华为云公网域名读取权限');
      } else {
        form.resetFields();
        onSaved(response.data);
        message.success(action === 'clear' ? '已清除华为云配置' : '华为云配置已保存');
      }
    } catch (error: any) {
      if (!error?.errorFields) message.error(error.message || '华为云配置操作失败');
    } finally {
      setPending(undefined);
    }
  };

  return <Modal
    title="华为云国际版 · 账号设置"
    open onCancel={onClose} closable={!pending} maskClosable={!pending} keyboard={!pending}
    footer={<div className="dnspod-settings-footer">
      <div>{config.source === 'config' && <Popconfirm
        title="清除华为云账号配置？" description="保留云端解析记录和 DNSPod 配置。"
        onConfirm={() => submit('clear')} okText="清除" cancelText="取消">
        <Button danger loading={pending === 'clear'} disabled={!!pending}>清除配置</Button>
      </Popconfirm>}</div>
      <Space>
        <Button onClick={() => submit('test')} loading={pending === 'test'} disabled={!!pending}>测试连接</Button>
        {canSave && <Button type="primary" onClick={() => submit('save')} loading={pending === 'save'} disabled={!!pending}>保存</Button>}
      </Space>
    </div>}
  >
    {config.problem && <Alert type="warning" showIcon message={config.problem} className="dnspod-modal-alert" />}
    <Form layout="vertical" form={form} disabled={!!pending} autoComplete="off" preserve={false}
      initialValues={{ ddns_ttl: config.ddns_ttl || 10 }}>
      {locked ? <Alert type="info" showIcon className="dnspod-modal-alert" message="凭证由服务器 HUAWEI_AK 和 HUAWEI_SK 管理" /> : <>
        <Form.Item name="ak" label="访问密钥 ID（AK）" rules={[{ required: needKeys, whitespace: true, message: '请输入 AK' }]}
          extra={needKeys ? '使用有公网 DNS 权限的华为云国际站 IAM 用户。' : '更换账号时请一起填写 AK 和 SK，两项留空保留现有凭证。'}>
          <Input autoComplete="off" placeholder={config.credential_masked || '请输入 AK'} />
        </Form.Item>
        <Form.Item name="sk" label="秘密访问密钥（SK）" rules={[{ required: needKeys, whitespace: true, message: '请输入 SK' }]}
          extra="保存新凭证前会读取公网域名列表，不修改云端记录。">
          <Input.Password autoComplete="new-password" placeholder={needKeys ? '请输入 SK' : '留空保留原密钥'} />
        </Form.Item>
      </>}
      <Form.Item name="ddns_ttl" label="新建记录默认 TTL" rules={[{ required: true, message: '请输入 TTL' }]}
        extra={config.ttl_env ? '由服务器 DDNS_TTL 管理，已有记录不受影响。' : '仅用于新建记录。编辑时保留原 TTL。'}>
        <InputNumber min={1} max={maxHuaweiTTL} precision={0} disabled={config.ttl_env || !!pending} addonAfter="秒" style={{ width: '100%' }} />
      </Form.Item>
    </Form>
  </Modal>;
}
