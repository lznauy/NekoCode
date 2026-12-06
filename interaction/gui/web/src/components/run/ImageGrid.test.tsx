import { fireEvent, render, screen } from '@testing-library/react'
import { expect, it, vi } from 'vitest'
import { ImageGrid } from './ImageGrid'
import { safeReadImageBase64 } from '../../lib/wails'
vi.mock('../../lib/wails', () => ({ safeReadImageBase64: vi.fn() }))

it('shows an unavailable image when reading fails', async () => {
  vi.mocked(safeReadImageBase64).mockRejectedValueOnce(new Error('missing'))
  render(<ImageGrid images={[{ path: '/missing.png', width: 0, height: 0 }]} />)
  expect(await screen.findByText(/图片已丢失/)).toBeInTheDocument()
  expect(screen.queryByText('加载中…')).not.toBeInTheDocument()
})

it('opens the full-size image outside the transformed message row', async () => {
  vi.mocked(safeReadImageBase64).mockResolvedValueOnce('data:image/png;base64,eA==')
  const { container } = render(
    <div style={{ transform: 'translateY(200px)' }}>
      <ImageGrid images={[{ path: 'photo.png', width: 32, height: 48 }]} />
    </div>,
  )
  fireEvent.click(await screen.findByRole('img', { name: 'photo.png' }))
  expect(screen.getAllByRole('img', { name: 'photo.png' })).toHaveLength(2)
  expect(container.querySelectorAll('img')).toHaveLength(1)
  fireEvent.keyDown(window, { key: 'Escape' })
  expect(screen.getAllByRole('img', { name: 'photo.png' })).toHaveLength(1)
})
