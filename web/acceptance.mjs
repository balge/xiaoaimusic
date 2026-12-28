import {chromium} from 'playwright'
import assert from 'node:assert/strict'
const browser=await chromium.launch({channel:'chrome',args:['--autoplay-policy=no-user-gesture-required']})
try{
const page=await browser.newPage({viewport:{width:1300,height:850}})
const errors=[]
page.on("pageerror",e=>errors.push(e.message))
page.setDefaultTimeout(8000)
await page.goto(process.env.TEST_URL??'http://localhost:19867')
await page.locator('.primary:enabled').waitFor()
if(await page.locator('[name=code]').count())await page.fill('[name=code]',process.env.TEST_CODE??'local-only-test')
await page.fill('[name=password]','temp-testing-only')
await page.click('.primary')
await page.waitForSelector('.tile')
await page.screenshot({path:'.work/desktop.png'})
await page.click('button[title="播放这首"]')
await page.waitForFunction(()=>document.querySelector("audio").currentTime>0)
await page.waitForSelector('text=播放结束')
await page.setViewportSize({width:390,height:844})
await page.screenshot({path:'.work/mobile.png'})
for (const name of ["音箱","队列","音源","记录","设置","点歌"]){
 await page.locator("nav").getByText(name,{exact:true}).click()
 assert(await page.evaluate(()=>document.documentElement.scrollWidth<=window.innerWidth),name)
}
await page.locator("nav").getByText("音箱").click()
await page.click("button:has-text('提交')")
await page.locator("nav").getByText("记录").click()
await page.waitForSelector("text=观察 · 小爱播放")
assert.deepEqual(errors,[])
console.log('PASS login, audio progression, queue end, observation, six mobile pages, no JS errors')
}finally{await browser.close()}
