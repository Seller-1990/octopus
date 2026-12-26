
'use client';

import { useEffect, useRef } from 'react';
import { motion, AnimatePresence } from "motion/react"
import { usePathname } from 'next/navigation';
import { useAuth } from '@/api/endpoints/user';
import { LoginForm } from '@/components/modules/login';
import { APIKeyDashboard } from '@/components/modules/apikey-dashboard';
import { ContentLoader } from '@/route/content-loader';
import { NavBar, useNavStore } from '@/components/modules/navbar';
import { useTranslations } from 'next-intl'
import Logo from '@/components/modules/logo';
import { Toolbar } from '@/components/modules/toolbar';
import { NotifyBell } from '@/components/common/NotifyBell';
import { ChannelTabSwitcher } from '@/components/modules/channel/TabSwitcher';
import { ProxyPoolDialog } from '@/components/modules/proxy-pool/ProxyPoolDialog';
import { ENTRANCE_VARIANTS } from '@/lib/animations/fluid-transitions';
import { useQueryClient } from '@tanstack/react-query';
import { CONTENT_MAP } from '@/route';
import { selectBootstrapPrefetches } from './bootstrap-prefetch';
import { apiClient } from '@/api/client';
import { logger } from '@/lib/logger';

export function AppContainer() {
    const { isAuthenticated, isAPIKeyAuth, isLoading: authLoading } = useAuth();
    const pathname = usePathname();
    const { activeItem, direction } = useNavStore();
    const t = useTranslations('navbar');
    const queryClient = useQueryClient();

    const bootstrapStartedRef = useRef(false);

    // 首屏最早的 server-rendered loader：一旦客户端开始渲染，就淡出移除
    useEffect(() => {
        const el = document.getElementById('initial-loader');
        if (!el) return;

        el.classList.add('octo-hide');
        const timer = setTimeout(() => el.remove(), 220);
        return () => clearTimeout(timer);
    }, []);

    // 按当前路由预取首屏查询 — 不阻塞内容渲染，React Query 缓存就绪后自动触发组件重渲染
    useEffect(() => {
        if (authLoading) return;
        if (!isAuthenticated) return;

        if (bootstrapStartedRef.current) return;
        bootstrapStartedRef.current = true;

        const component = CONTENT_MAP[activeItem];
        const prefetches: Array<Promise<unknown>> = component?.preload
            ? [component.preload()]
            : [];

        for (const { queryKey, path } of selectBootstrapPrefetches(
            pathname,
            isAPIKeyAuth,
        )) {
            prefetches.push(
                queryClient.prefetchQuery({
                    queryKey: [...queryKey],
                    queryFn: async () => apiClient.get(path),
                })
            );
        }

        // 后台静默运行，不阻塞渲染
        Promise.allSettled(prefetches).catch((e) => {
            logger.warn('bootstrap prefetch failed:', e);
        });
    }, [authLoading, isAuthenticated, isAPIKeyAuth, pathname, activeItem, queryClient]);

    // 仅在真实 await 校验 token 期间显示 loader；认证就绪即渲染对应分支
    if (authLoading) {
        return (
            <div className="min-h-screen flex items-center justify-center bg-background">
                <Logo size={120} animate />
            </div>
        );
    }

    // API Key 认证模式 - 显示 API Key Dashboard
    if (isAPIKeyAuth) {
        return (
            <AnimatePresence mode="wait">
                <APIKeyDashboard key="apikey-dashboard" />
            </AnimatePresence>
        );
    }

    // 登录页面
    if (!isAuthenticated) {
        return (
            <AnimatePresence mode="wait">
                <LoginForm key="login" />
            </AnimatePresence>
        );
    }

    // 主界面
    return (
        <motion.div
            key="main-app"
            initial={{ opacity: 0 }}
            animate={{ opacity: 1 }}
            transition={{ duration: 0.3 }}
            className="mx-auto flex h-dvh w-full max-w-[1440px] flex-col overflow-hidden px-3 md:grid md:grid-cols-[auto_1fr] md:gap-6 md:px-6"
        >
            <NavBar />
            <main className="flex min-h-0 w-full min-w-0 flex-1 flex-col">
                <header className="my-6 flex flex-none items-start gap-x-2 px-2">
                    <Logo size={48} />
                    <div className="flex-1 overflow-hidden pb-2 sm:pb-0">
                        <AnimatePresence mode="wait" custom={direction}>
                            <motion.div
                                key={activeItem}
                                custom={direction}
                                variants={{
                                    initial: (direction: number) => ({
                                        y: 32 * direction,
                                        opacity: 0
                                    }),
                                    animate: {
                                        y: 0,
                                        opacity: 1
                                    },
                                    exit: (direction: number) => ({
                                        y: -32 * direction,
                                        opacity: 0
                                    })
                                }}
                                initial="initial"
                                animate="animate"
                                exit="exit"
                                transition={{ duration: 0.3 }}
                                className="flex flex-col sm:flex-row sm:items-baseline gap-2 sm:gap-6"
                            >
                                <h1 className="text-3xl font-bold mt-1">{t(activeItem)}</h1>
                                {activeItem === 'channel' && <ChannelTabSwitcher />}
                            </motion.div>
                        </AnimatePresence>
                    </div>
                    <div className="ml-auto flex items-center gap-3 relative min-h-[36px]">
                        <NotifyBell />
                        <Toolbar />
                    </div>
                    <ProxyPoolDialog />
                </header>
                <AnimatePresence mode="wait" initial={false}>
                    <motion.div
                        key={activeItem}
                        variants={ENTRANCE_VARIANTS.content}
                        initial="initial"
                        animate="animate"
                        exit={{
                            opacity: 0,
                            scale: 0.98,
                        }}
                        transition={{ duration: 0.25 }}
                        className="h-full min-h-0 flex-1"
                    >
                        <ContentLoader activeRoute={activeItem} />
                    </motion.div>
                </AnimatePresence>
            </main>
        </motion.div>
    );
}
