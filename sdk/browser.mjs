/*!
mldsa44.js: sdk/mldsa44.mjs of Opermit (Apache-2.0) in one file with the parts of these libraries it uses:
viem, copyright (c) 2023-present weth, LLC
abitype, copyright (c) 2022-present weth, LLC
ox, copyright (c) 2023-present wevm
noble-hashes, noble-curves and noble-post-quantum, copyright (c) 2022 and 2024 Paul Miller (https://paulmillr.com)

The libraries are under the MIT License:

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
*/
// `npm run build` writes this as internal/web/static/mldsa44.js. CI checks that the file there is the result.
export * from './mldsa44.mjs';
export { createClient, getAddress, http } from 'viem';
export { createBundlerClient } from 'viem/account-abstraction';
