import { useEffect, useRef, type CSSProperties } from 'react';
import type { ECElementEvent, EChartsCoreOption, EChartsType, SetOptionOpts } from 'echarts/core';
import { echarts } from './echartsCore';

const DEFAULT_SET_OPTION_OPTS: SetOptionOpts = { notMerge: true };

interface EChartsViewProps {
  option: EChartsCoreOption;
  ariaLabel: string;
  className?: string;
  style?: CSSProperties;
  role?: string;
  setOptionOpts?: SetOptionOpts;
  onClick?: (event: ECElementEvent) => void;
}

export function EChartsView({
  option,
  ariaLabel,
  className,
  style,
  role = 'img',
  setOptionOpts = DEFAULT_SET_OPTION_OPTS,
  onClick,
}: EChartsViewProps) {
  const elementRef = useRef<HTMLDivElement | null>(null);
  const chartRef = useRef<EChartsType | null>(null);

  useEffect(() => {
    if (!elementRef.current) return;

    const chart = chartRef.current ?? echarts.init(elementRef.current);
    chartRef.current = chart;
    chart.setOption(option, setOptionOpts);
  }, [option, setOptionOpts]);

  useEffect(() => {
    const chart = chartRef.current;
    if (!chart) return;

    chart.off('click');
    if (onClick) {
      chart.on('click', onClick);
    }

    return () => {
      chart.off('click');
    };
  }, [onClick]);

  useEffect(() => {
    const element = elementRef.current;
    const chart = chartRef.current;
    if (!element || !chart) return;

    let rafId: number | null = null;
    const scheduleResize = () => {
      if (typeof requestAnimationFrame !== 'function') {
        chart.resize();
        return;
      }
      if (rafId !== null) return;
      rafId = requestAnimationFrame(() => {
        rafId = null;
        if (chartRef.current === chart) {
          chart.resize();
        }
      });
    };

    const observer =
      typeof ResizeObserver !== 'undefined' ? new ResizeObserver(scheduleResize) : null;
    if (observer) {
      observer.observe(element);
    } else {
      window.addEventListener('resize', scheduleResize);
    }

    return () => {
      if (rafId !== null && typeof cancelAnimationFrame === 'function') {
        cancelAnimationFrame(rafId);
      }
      observer?.disconnect();
      if (!observer) {
        window.removeEventListener('resize', scheduleResize);
      }
    };
  }, []);

  useEffect(
    () => () => {
      chartRef.current?.dispose();
      chartRef.current = null;
    },
    []
  );

  return (
    <div
      ref={elementRef}
      className={className}
      style={style}
      role={role}
      aria-label={ariaLabel}
    />
  );
}
