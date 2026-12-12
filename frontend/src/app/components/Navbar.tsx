'use client';

import Link from 'next/link';
import { usePathname } from 'next/navigation';

const navItems = [
  { href: '/swarms', label: 'Swarms' },
  { href: '/experiments', label: 'Experiments' },
  { href: '/fleet', label: 'Fleet' },
  { href: '/settings', label: 'Settings' },
];

export default function Navbar() {
  const pathname = usePathname();

  return (
    <nav className="navbar">
      <div className="navbar-left">
        <Link href="/experiments" className="navbar-brand" aria-label="agent-orch, experiments">
          <span className="navbar-title">agent-orch</span>
        </Link>
      </div>
      <div className="navbar-links">
        {navItems.map((item) => {
          const isActive =
            pathname.startsWith(item.href) ||
            (item.href === '/experiments' && pathname.startsWith('/trials'));
          return (
            <Link
              key={item.href}
              href={item.href}
              className={`navbar-link ${isActive ? 'navbar-link-active' : ''}`}
            >
              {item.label}
            </Link>
          );
        })}
      </div>
    </nav>
  );
}
