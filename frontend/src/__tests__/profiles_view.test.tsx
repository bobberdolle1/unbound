import { fireEvent, render, screen, within } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';
import { ProfilesView } from '../components/views/ProfilesView';

function propsFor(sortedProfiles: string[]) {
  return {
    sortedProfiles,
    selectedProfile: sortedProfiles[0],
    setSelectedProfile: vi.fn(),
    favoriteProfiles: [] as string[],
    platform: 'windows',
    isConnected: false,
    isBusy: false,
    openLuaEditor: vi.fn(),
    openStrategyLab: vi.fn(),
  };
}

describe('ProfilesView', () => {
  it('keeps favorites and the exact selected ID when adding an arbitrary saved strategy', () => {
    const current = 'Games & Steam (Game Filter)';
    const saved = 'Adaptive (Experimental) — моя сеть';
    const props = propsFor([current, 'Recommended (hostfakesplit)']);
    props.favoriteProfiles.push(current, 'Удалённый профиль');
    const { rerender } = render(<ProfilesView {...props} />);
    rerender(<ProfilesView {...props} sortedProfiles={[...props.sortedProfiles, saved]} />);

    const favorites = within(screen.getByRole('group', { name: 'Избранное' }));
    expect(favorites.getByRole('button', { name: current, pressed: true })).toBeDefined();
    expect(screen.getAllByRole('button', { name: current })).toHaveLength(1);
    expect(screen.queryByText('Удалённый профиль')).toBeNull();
    const additional = within(screen.getByRole('group', { name: 'Свои и дополнительные' }));
    fireEvent.click(additional.getByRole('button', { name: saved }));
    expect(props.setSelectedProfile).toHaveBeenCalledWith(saved);
  });

  it('only offers the Lua builder while the exact capability is in the current catalog', () => {
    const props = propsFor(['Custom Profile — копия', 'custom profile', 'Custom Profile ']);
    props.favoriteProfiles.push('Custom Profile');
    const { rerender } = render(<ProfilesView {...props} />);
    const builder = { name: 'Конструктор Lua' };
    expect(screen.queryByRole('button', builder)).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'Custom Profile — копия' }));
    expect(props.openLuaEditor).not.toHaveBeenCalled();

    rerender(<ProfilesView {...props} sortedProfiles={['Custom Profile']} />);
    fireEvent.click(screen.getByRole('button', builder));
    expect(props.openLuaEditor).toHaveBeenCalledTimes(1);
    rerender(<ProfilesView {...props} sortedProfiles={[]} selectedProfile="Custom Profile" />);
    expect(screen.queryByRole('button', builder)).toBeNull();
  });

  it.each([{ isConnected: true }, { isBusy: true }])('locks direct selection and editors during %o', (state) => {
    const props = propsFor(['Recommended (hostfakesplit)', 'Custom Profile']);
    render(<ProfilesView {...props} {...state} />);
    fireEvent.click(screen.getByRole('button', { name: 'Custom Profile' }));
    fireEvent.click(screen.getByRole('button', { name: 'Конструктор Lua' }));
    fireEvent.click(screen.getByRole('button', { name: 'Strategy Lab' }));
    expect(props.setSelectedProfile).not.toHaveBeenCalled();
    expect(props.openLuaEditor).not.toHaveBeenCalled();
    expect(props.openStrategyLab).not.toHaveBeenCalled();
  });

  it('distinguishes QUIC processing on Linux from TCP-only mode on macOS for the same ID', () => {
    const name = 'YouTube QUIC Aggressive';
    const props = propsFor([name, 'Standard HTTPS/QUIC']);
    const { rerender } = render(<ProfilesView {...props} platform="linux" />);
    const services = within(screen.getByRole('group', { name: 'Для отдельных сервисов' }));
    expect(services.getByRole('button', { name, description: /обработкой QUIC/ })).toBeDefined();
    rerender(<ProfilesView {...props} platform="darwin" />);
    expect(screen.getByRole('button', { name, description: /только TCP, без обработки QUIC/ })).toBeDefined();
    expect(screen.getByRole('button', { name: 'Standard HTTPS/QUIC', description: /без обработки QUIC/ })).toBeDefined();
    expect(screen.queryByRole('button', { name: 'Конструктор Lua' })).toBeNull();
  });
});
