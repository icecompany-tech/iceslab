// Keep React's production JSX functions as static bindings shared by all panel screens.
import runtime from 'react/jsx-runtime'

export const { Fragment, jsx, jsxs } = runtime
