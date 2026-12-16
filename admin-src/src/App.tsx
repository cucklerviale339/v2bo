import React, { useEffect, useMemo, useState } from 'react';
import { Layout, Button, ConfigProvider, Dropdown, Result, Space, theme, Typography } from 'antd';
import {
  AppstoreOutlined, DashboardOutlined, UserOutlined, ShoppingCartOutlined, ClusterOutlined,
  SettingOutlined, FileTextOutlined, GiftOutlined, CreditCardOutlined, QuestionCircleOutlined,
  MessageOutlined, MenuFoldOutlined, MenuUnfoldOutlined, LogoutOutlined, DeploymentUnitOutlined,
  ShareAltOutlined, DatabaseOutlined, BellOutlined, DownOutlined, SafetyCertificateOutlined, GlobalOutlined
} from '@ant-design/icons';
import zhCN from 'antd/locale/zh_CN';
import Login from './pages/Login';
import Dashboard from './pages/Dashboard';
import OnlineAnalyticsPage from './pages/OnlineAnalyticsPage';
import AIOpsPage from './pages/AIOpsPage';
import UserPage from './pages/UserPage';
import OrderPage from './pages/OrderPage';
import ServerManage from './pages/ServerManage';
import TicketPage, { TicketDetailPage } from './pages/TicketPage';
import ConfigPage from './pages/ConfigPage';
import QueuePage from './pages/QueuePage';
import InviteCampaignPage from './pages/InviteCampaignPage';
import GenericResourcePage from './pages/GenericResourcePage';
import PlanPage from './pages/PlanPage';
import PaymentPage from './pages/PaymentPage';
import CouponPage from './pages/CouponPage';
import GiftcardPage from './pages/GiftcardPage';
import NoticePage from './pages/NoticePage';
import KnowledgePage from './pages/KnowledgePage';
import ServerRoutePage from './pages/ServerRoutePage';
import ClientEntryPage from './pages/ClientEntryPage';
import NodeAddressPage from './pages/NodeAddressPage';
import { canonicalRoute } from './pages/route-plan/model';
import { RoutePlanContext, useRouteQuery, Wait } from './pages/route-plan/data';
import InsiderPage from './pages/InsiderPage';
import SubscribeCenterPage from './pages/SubscribeCenterPage';
import DNSPodPage from './pages/DNSPodPage';
import DNSFailoverPage from './pages/DNSFailoverPage';
import './styles/dns.css';
import './styles/subscribe.css';
import { checkLogin, clearAuth, getAdminUserInfo, getAuth, getCurrentUserInfo, getSettings, pathAdminSegment, setAdminUserInfo } from './lib/api';

const { Header, Sider, Content } = Layout;
const MOBILE_QUERY = '(max-width: 768px)';

function getIsMobileViewport() {
  if (typeof window === 'undefined' || !window.matchMedia) return false;
  return window.matchMedia(MOBILE_QUERY).matches;
}

const menu = [
  { type: 'item', key: '/dashboard', icon: <DashboardOutlined />, label: '仪表盘' },
  { type: 'item', key: '/config/ai-ops', icon: <MessageOutlined />, label: 'AI 运维' },
  { type: 'heading', key: 'setting-heading', label: '设置' },
  { type: 'item', key: '/config/system', icon: <SettingOutlined />, label: '系统配置' },
  { type: 'item', key: '/config/payment', icon: <CreditCardOutlined />, label: '支付配置' },
  { type: 'heading', key: 'server-heading', label: '服务器' },
  { type: 'item', key: '/server/manage', icon: <DeploymentUnitOutlined />, label: '节点管理' },
  { type: 'item', key: '/server/group', icon: <DatabaseOutlined />, label: '权限组管理' },
  { type: 'item', key: '/server/route', icon: <ShareAltOutlined />, label: '路由管理' },
  { type: 'item', key: '/server/client-entry', icon: <ClusterOutlined />, label: '客户端入口' },
  { type: 'item', key: '/server/address', icon: <DatabaseOutlined />, label: '入口管理' },
  { type: 'item', key: '/server/insider', icon: <UserOutlined />, label: '内鬼管理' },
  { type: 'item', key: '/subscribe-center', icon: <SafetyCertificateOutlined />, label: '订阅中心' },
  { type: 'item', key: '/dns', icon: <GlobalOutlined />, label: '域名解析' },
  { type: 'item', key: '/dns-failover', icon: <GlobalOutlined />, label: '备用监控' },
  { type: 'heading', key: 'finance-heading', label: '财务' },
  { type: 'item', key: '/plan', icon: <AppstoreOutlined />, label: '订阅管理' },
  { type: 'item', key: '/order', icon: <ShoppingCartOutlined />, label: '订单管理' },
  { type: 'item', key: '/coupon', icon: <GiftOutlined />, label: '优惠券管理' },
  { type: 'item', key: '/giftcard', icon: <GiftOutlined />, label: '礼品卡管理' },
  { type: 'item', key: '/invite-campaign', icon: <ShareAltOutlined />, label: '活动任务' },
  { type: 'heading', key: 'user-heading', label: '用户' },
  { type: 'item', key: '/user', icon: <UserOutlined />, label: '用户管理' },
  { type: 'item', key: '/notice', icon: <BellOutlined />, label: '公告管理' },
  { type: 'item', key: '/ticket', icon: <MessageOutlined />, label: '工单管理' },
  { type: 'item', key: '/knowledge', icon: <QuestionCircleOutlined />, label: '知识库管理' },
  { type: 'heading', key: 'metric-heading', label: '指标' },
  { type: 'item', key: '/queue', icon: <DatabaseOutlined />, label: '队列监控' },
];

function normalizePath() {
  const normalizeWithSearch = (value: string) => {
    return value || '/dashboard';
  };
  if (location.hash.startsWith('#/')) return normalizeWithSearch(location.hash.slice(1));
  const settings = getSettings();
  const adminPath = String(settings.secure_path || pathAdminSegment()).replace(/^\/+|\/+$/g, '');
  let p = location.pathname;
  if (adminPath && p.startsWith(`/${adminPath}`)) p = p.slice(adminPath.length + 1) || '/dashboard';
  if (p.startsWith('/assets/admin-new')) p = p.slice('/assets/admin-new'.length) || '/dashboard';
  if (p === '/' || p === '') return '/dashboard';
  return normalizeWithSearch(`${p}${location.search}`);
}

function Page({ path }: { path: string }) {
  const route = path.split('?')[0];
  const restricted = getSettings().restricted_access === true;
  if (route === '/config/ai-ops' && restricted) return <Result status="info" title="AI 运维" subTitle="暂未连接 AI 服务" />;
  if (route === '/config/ai-ops') return <AIOpsPage />;
  if (route === '/dashboard/online') return <OnlineAnalyticsPage />;
  if (route === '/dashboard') return <Dashboard />;
  if (route === '/user') return <UserPage />;
  if (route === '/plan') return <PlanPage />;
  if (route === '/order') return <OrderPage />;
  if (route === '/server/manage') return <ServerManage path={path} />;
  if (route === '/server/group') return <GenericResourcePage name="serverGroups" />;
  if (route === '/server/route') return <ServerRoutePage />;
  if (route === '/server/client-entry') return <ClientEntryPage />;
  if (route === '/server/address') return <NodeAddressPage key={path} path={path} />;
  if (route === '/server/insider') return <InsiderPage path={path} />;
  if (route === '/config/system') return <ConfigPage readOnly={restricted} />;
  if (route === '/config/payment') return <PaymentPage readOnly={restricted} />;
  if (route === '/config/subscribe-guard') return <SubscribeCenterPage initialTab="settings" />;
  if (route === '/subscribe-center') return <SubscribeCenterPage />;
  const ticketMatch = route.match(/^\/ticket\/(\d+)/);
  if (ticketMatch) return <TicketDetailPage ticketId={ticketMatch[1]} />;
  if (route === '/ticket') return <TicketPage />;
  if (route === '/notice') return <NoticePage />;
  if (route === '/coupon') return <CouponPage />;
  if (route === '/giftcard') return <GiftcardPage />;
  if (route === '/knowledge') return <KnowledgePage />;
  if (route === '/queue') return <QueuePage />;
  if (route === '/subscribe-access') return <SubscribeCenterPage />;
  if (route === '/dns') return <DNSPodPage readOnly={restricted} />;
  if (route === '/dns-failover') return <DNSFailoverPage path={path} />;
  if (route === '/invite-campaign') return <InviteCampaignPage />;
  return <Dashboard />;
}

export default function App() {
  const [authed, setAuthed] = useState(!!getAuth());
  const [isMobile, setIsMobile] = useState(getIsMobileViewport);
  const [collapsed, setCollapsed] = useState(() => getIsMobileViewport());
  const [adminUser, setAdminUser] = useState(() => getAdminUserInfo());
  const [path, setPath] = useState(normalizePath());
  const routing = useRouteQuery('state', {}, authed);
  const activePath = canonicalRoute(path, routing.data?.enabled === true);
  const settings = getSettings();
  const title = settings.title || 'Forest';
  const logo = settings.logo;
  const adminPath = String(settings.secure_path || pathAdminSegment() || 'localadmin').replace(/^\/+|\/+$/g, '');

  useEffect(() => {
    if (!window.matchMedia) return;
    const media = window.matchMedia(MOBILE_QUERY);
    const syncViewport = () => {
      const mobile = media.matches;
      setIsMobile(mobile);
      if (mobile) setCollapsed(true);
      else setCollapsed(false);
    };
    syncViewport();
    if (media.addEventListener) media.addEventListener('change', syncViewport);
    else media.addListener(syncViewport);
    return () => {
      if (media.removeEventListener) media.removeEventListener('change', syncViewport);
      else media.removeListener(syncViewport);
    };
  }, []);

  useEffect(() => {
    if (!getAuth()) return;
    checkLogin().then(async (r) => {
      if (!r.data?.is_admin) {
        clearAuth();
        setAdminUser({});
        setAuthed(false);
        return;
      }
      try {
        const info = await getCurrentUserInfo();
        const user = info.data || {};
        if (user.email) {
          setAdminUserInfo(user);
          setAdminUser(user);
        }
      } catch {
        setAdminUser(getAdminUserInfo());
      }
    }).catch(() => {
      clearAuth();
      setAdminUser({});
      setAuthed(false);
    });
  }, []);
  useEffect(() => { const f=()=>setPath(normalizePath()); window.addEventListener('popstate',f); window.addEventListener('hashchange',f); return()=>{ window.removeEventListener('popstate',f); window.removeEventListener('hashchange',f); }; }, []);

  const selected = useMemo(() => {
    const route = activePath.split('?')[0];
    if (route === '/subscribe-access' || route === '/config/subscribe-guard') return ['/subscribe-center'];
    return [route.startsWith('/ticket/') ? '/ticket' : route];
  }, [activePath]);
  const navigate = (key: string) => { if (!key.startsWith('/')) return; history.pushState(null, '', `/${adminPath}${key}`); setPath(key); if (isMobile) setCollapsed(true); };
  const navItems = menu.filter(item=>item.key!=='/server/address'||routing.data?.enabled===false).map((item) => item.type === 'heading'
    ? <li key={item.key} className="nav-main-heading">{item.label}</li>
    : <li key={item.key} className="nav-main-item"><button className={`nav-main-link ${selected.includes(item.key) ? 'active' : ''}`} onClick={() => navigate(item.key)}><span className="nav-main-link-icon">{item.icon}</span>{!collapsed && <span className="nav-main-link-name">{item.key==='/server/client-entry' && routing.data?.enabled ? '客户端分组' : item.label}</span>}</button></li>);
  if (!authed) return <ConfigProvider locale={zhCN}><Login onDone={() => { setAdminUser(getAdminUserInfo()); setAuthed(true); }} /></ConfigProvider>;

  const isTicketDetailPath = /^\/ticket\/\d+/.test(path);
  const requiresRouting = ['/server/manage','/server/address','/server/client-entry','/server/insider','/dns-failover'].includes(activePath.split('?')[0]);
  const currentPage = requiresRouting && !routing.data ? <Wait {...routing}/> :
    <RoutePlanContext.Provider value={routing.data || null}><Page key={activePath} path={activePath} /></RoutePlanContext.Provider>;
  const adminDisplayName = String(adminUser.email || adminUser.account || adminUser.name || 'Admin');
  const logout = () => {
    clearAuth();
    setAdminUser({});
    setAuthed(false);
  };

  return <ConfigProvider locale={zhCN} theme={{ algorithm: theme.defaultAlgorithm, token: { colorPrimary: '#111111', colorInfo: '#111111', borderRadius: 4, colorLink: '#111111' } }}>
    {isTicketDetailPath ? <Page key={path} path={path} /> :
    <Layout className={`admin-layout${isMobile ? ' admin-layout-mobile' : ''}`}>
      <Sider width={238} collapsedWidth={0} collapsible collapsed={collapsed} trigger={null} className="admin-sider">
        <div className="brand"><div className="brand-mark">{logo ? <img src={logo} alt="logo" /> : 'F'}</div>{!collapsed && <Typography.Text strong>{title}</Typography.Text>}</div>
        <nav className="legacy-nav"><ul className="nav-main">{navItems}</ul></nav>
      </Sider>
      {isMobile && !collapsed && <div className="admin-sider-mask" onClick={() => setCollapsed(true)} />}
      <Layout>
        <Header className="admin-header"><Button type="text" aria-label={collapsed ? '展开菜单' : '收起菜单'} icon={collapsed ? <MenuUnfoldOutlined/> : <MenuFoldOutlined/>} onClick={()=>setCollapsed((value)=>!value)} /><div className="header-spacer"/><Dropdown trigger={['click']} menu={{ items: [{ key: 'logout', icon: <LogoutOutlined />, label: '退出登录', onClick: logout }] }}><Button type="text" className="admin-account-button"><Space size={6}><UserOutlined /><span className="admin-account-name" title={adminDisplayName}>{adminDisplayName}</span><DownOutlined /></Space></Button></Dropdown></Header>
        <Content className="admin-content">
          {currentPage}
        </Content>
      </Layout>
    </Layout>}
  </ConfigProvider>;
}
