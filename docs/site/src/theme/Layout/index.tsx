// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

import {useLocation} from '@docusaurus/router';
import useBaseUrl from '@docusaurus/useBaseUrl';
import {useColorMode} from '@docusaurus/theme-common';
import OriginalLayout from '@theme-original/Layout';
import type {Props} from '@theme/Layout';
import {useEffect} from 'react';

import styles from './styles.module.css';

function ThemeColor(): null {
  const {colorMode} = useColorMode();

  useEffect(() => {
    const rootStyle = window.getComputedStyle(document.documentElement);
    const navigation = rootStyle.getPropertyValue('--proctor-canvas').trim();
    let meta = document.querySelector<HTMLMetaElement>('meta[name="theme-color"]');
    if (!meta) {
      meta = document.createElement('meta');
      meta.name = 'theme-color';
      document.head.append(meta);
    }
    if (navigation) meta.content = navigation;
  }, [colorMode]);
  return null;
}

export default function Layout({children, ...props}: Props): React.JSX.Element {
  const location = useLocation();
  const homePath = useBaseUrl('/');
  const isHome = location.pathname.replace(/\/$/, '') === homePath.replace(/\/$/, '');

  return (
    <OriginalLayout {...props}>
      <ThemeColor />
      <div className={isHome ? `${styles.shell} ${styles.home}` : styles.shell}>
        {children}
      </div>
    </OriginalLayout>
  );
}
