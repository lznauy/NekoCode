import { createContext, useContext } from 'react'

export const ScrollContext = createContext<React.RefObject<HTMLDivElement | null>>({ current: null })
export const useScrollContainer = () => useContext(ScrollContext)
